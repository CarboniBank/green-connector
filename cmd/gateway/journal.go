package main

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"sort"
	"syscall"
	"time"
)

// The outcomes a journal entry records (A4 §5.5).
const (
	outcomeHeld      = "HELD"      // 201/202: a new batch
	outcomeDuplicate = "DUPLICATE" // 200: the door already holds these readings, by the retry identity — success
	outcomeRefused   = "REFUSED"   // every other 4xx: a judgment on the bytes or the registration, not re-sent
	outcomeTransient = "TRANSIENT" // retries exhausted on a transport fault, 429, 500, 502, 503 or 504: left for the next run
	// outcomeUnexpected is any other answer — a 1xx or 3xx, another 2xx, another 5xx, or a TLS handshake either end
	// refused: no judgment on the bytes, never retried within the run and never counted refused, so the next run sends
	// it again (A4 §5.5).
	outcomeUnexpected = "UNEXPECTED"
	// outcomeAnchored records a later poll of A4 §5.2 that found a held batch ANCHORED, with its topic_a_seq: the
	// operator's own record that the submission anchored (A4 §5.5). It sends nothing and covers no interval.
	outcomeAnchored = "ANCHORED"
)

// entry is one line of the journal: what the gateway sent and what the door answered. The journal is the gateway's
// own record, append-only, one JSON object per line — never the registry's, which holds the batch itself.
type entry struct {
	At    string `json:"at"`
	Meter string `json:"meter_id"`
	// MeterSerial is the meter's serial, in A1's normal form, where the device map resolved the series (A4 §5.5).
	MeterSerial string `json:"meter_serial,omitempty"`
	Direction   string `json:"direction"`
	PeriodStart string `json:"period_start"`
	PeriodEnd   string `json:"period_end"`
	// Period is the configured submission period (`hour`, `12h`, `day`); a batch may be shorter — a gap, a partial
	// first period, a split hour.
	Period          string `json:"period,omitempty"`
	IntervalMinutes int    `json:"interval_minutes"`
	Readings        int    `json:"readings"`
	TotalWh         int64  `json:"total_wh"`
	ReadingsHash    string `json:"readings_hash"`
	// HeadDigest is the digest of the signed document, hex — the 32 bytes the key signed, which A6 §1.4's reconciler
	// matches an unmatched Transit signature to.
	HeadDigest    string `json:"head_digest,omitempty"`
	Attempts      int    `json:"attempts"`
	HTTPStatus    int    `json:"http_status,omitempty"`
	Outcome       string `json:"outcome"`
	IngestBatchID string `json:"ingest_batch_id,omitempty"`
	Status        string `json:"status,omitempty"`
	// DoorCode is the `error_code` the door answered, as the gateway READ it: the gateway emits no wire code.
	DoorCode string `json:"door_error_code,omitempty"`
	// Split marks a refusal the gateway answered by sending the batch again hour by hour, in the same run (A4 §5.5,
	// decision-log E349): its intervals are not held refused, because each hour's own entry says what became of it.
	Split     bool   `json:"split,omitempty"`
	TopicASeq int64  `json:"topic_a_seq,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// journal is the open journal, held under an exclusive lock for the run so two runs never interleave.
type journal struct {
	f    *os.File
	lock *os.File
	// done holds, per series, the interval starts a HELD or DUPLICATE batch covered, and refused those a REFUSED batch
	// covered that was not split — each with its length in minutes, a refusal with the door's code: what the next run
	// does not send again (a refusal unless re-sent on request), and what counts towards a period's completeness.
	// Both hold only entries that end after foldFrom: a run asks about no interval older than its window's floor, so
	// the index stays the size of the window however long the file grows. The file itself is never pruned.
	done     map[Series]map[int64]int
	refused  map[Series]map[int64]refusal
	foldFrom time.Time
	// pending is every held batch the journal has not yet seen ANCHORED, in journal order, whatever its age: what the
	// run polls (A4 §5.2).
	pending  []entry
	anchored map[string]bool
	log      *slog.Logger
}

// refusal is one interval a REFUSED batch covered: its length and the code the door answered.
type refusal struct {
	minutes int
	code    string
}

// journalMargin is how far before the window's floor the working index still folds an entry in: a day, so an entry
// whose period straddles the floor, and a run that crosses an hour while it works, are both held whole.
const journalMargin = 24 * time.Hour

// openJournal opens the state directory's journal under the run's lock and folds in every entry that ends after
// foldFrom; the zero time folds every entry.
func openJournal(dir string, foldFrom time.Time, log *slog.Logger) (*journal, error) {
	if dir == "" {
		return nil, errors.New("-state-dir is required: the journal of what was sent and answered lives there")
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}
	lock, err := os.OpenFile(filepath.Join(dir, "lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, errors.Join(fmt.Errorf("another gateway run holds %s: %w", dir, err), lock.Close())
	}
	if log == nil {
		log = slog.New(slog.DiscardHandler)
	}
	j := &journal{lock: lock, done: map[Series]map[int64]int{}, refused: map[Series]map[int64]refusal{},
		anchored: map[string]bool{}, foldFrom: foldFrom, log: log}
	path := filepath.Join(dir, "journal.jsonl")
	if err := j.load(path); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	if j.f, err = os.OpenFile(path, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o600); err != nil {
		return nil, errors.Join(err, j.Close())
	}
	return j, nil
}

// maxJournalLine bounds one line of the journal: an entry is a few hundred bytes.
const maxJournalLine = 1 << 20

// load folds every entry of an existing journal in; a journal that does not exist yet is empty. A line it cannot read
// refuses the run: an answer dropped would be re-sent, and a refusal dropped re-sent every run.
//
// One line is not a record and is dropped: a LAST line with no newline that does not parse. record writes an entry and
// its newline in one write, so such a fragment is an append a full disk or a crash cut short — an answer that was
// never recorded. It is cut off, with a WARN, and the run goes on: the next pass sends that period again and records
// its answer whole. A last line that parses and only lacks its newline is a record, kept and terminated.
func (j *journal) load(path string) (err error) {
	raw, err := os.OpenFile(path, os.O_RDWR, 0o600)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { err = errors.Join(err, raw.Close()) }()
	r := bufio.NewReaderSize(raw, 1<<16)
	var off int64
	for n := 1; ; n++ {
		line, rerr := r.ReadBytes('\n')
		if rerr != nil && !errors.Is(rerr, io.EOF) {
			return rerr
		}
		if len(line) > maxJournalLine {
			return fmt.Errorf("%s:%d: the line is longer than any entry the gateway writes", path, n)
		}
		torn := errors.Is(rerr, io.EOF) && len(line) > 0 // the last line, with no newline
		if body := bytes.TrimSuffix(line, []byte("\n")); len(body) > 0 {
			var e entry
			switch uerr := json.Unmarshal(body, &e); {
			case uerr == nil:
				j.note(e)
				if torn {
					if _, err := raw.WriteAt([]byte("\n"), off+int64(len(line))); err != nil {
						return fmt.Errorf("%s:%d: terminating the last entry: %w", path, n, err)
					}
				}
			case torn:
				if err := raw.Truncate(off); err != nil {
					return fmt.Errorf("%s:%d: cutting off an incomplete last line: %w", path, n, err)
				}
				if err := raw.Sync(); err != nil {
					return fmt.Errorf("%s:%d: syncing the journal: %w", path, n, err)
				}
				j.log.Warn("the journal's last line was an incomplete append — a write a full disk or a crash cut "+
					"short — and is cut off; its period is sent again and its answer recorded", "journal", path,
					"line", n, "bytes", len(line))
			default:
				return fmt.Errorf("%s:%d: %w — the line is not an entry the gateway wrote. Repair or remove it, or move "+
					"the journal aside: the next pass then sends the window again, and the door answers 200 for every "+
					"batch it holds", path, n, uerr)
			}
		}
		off += int64(len(line))
		if rerr != nil {
			return nil
		}
	}
}

// note folds one entry into what the journal says is done.
func (j *journal) note(e entry) {
	held := false
	switch e.Outcome {
	case outcomeHeld, outcomeDuplicate:
		held = true
		if e.IngestBatchID != "" {
			if e.Status == "ANCHORED" {
				j.anchored[e.IngestBatchID] = true
			} else if !j.anchored[e.IngestBatchID] {
				j.pending = append(j.pending, e)
			}
		}
	case outcomeRefused:
		if e.Split {
			return // each hour of a split batch has its own entry
		}
	case outcomeAnchored:
		j.anchored[e.IngestBatchID] = true
		return
	default:
		return
	}
	start, err1 := time.Parse(time.RFC3339, e.PeriodStart)
	end, err2 := time.Parse(time.RFC3339, e.PeriodEnd)
	if err1 != nil || err2 != nil || e.IntervalMinutes <= 0 || !end.After(j.foldFrom) {
		return
	}
	s := Series{Meter: e.Meter, Direction: e.Direction}
	if held && j.done[s] == nil {
		j.done[s] = map[int64]int{}
	}
	if !held && j.refused[s] == nil {
		j.refused[s] = map[int64]refusal{}
	}
	for t := start; t.Before(end); t = t.Add(time.Duration(e.IntervalMinutes) * time.Minute) {
		if held {
			j.done[s][t.Unix()] = e.IntervalMinutes
		} else {
			j.refused[s][t.Unix()] = refusal{minutes: e.IntervalMinutes, code: e.DoorCode}
		}
	}
}

// skip reports whether the interval is already held, or was refused and is not to be re-sent.
func (j *journal) skip(s Series, t time.Time, retryRefused bool) bool {
	if _, ok := j.done[s][t.Unix()]; ok {
		return true
	}
	_, refused := j.refused[s][t.Unix()]
	return !retryRefused && refused
}

// spans is every interval the journal holds for s, held or refused, that starts in [from, to): what a period's
// completeness counts beside the source's own intervals (A4 §5.5).
func (j *journal) spans(s Series, from, to time.Time) [][2]time.Time {
	var out [][2]time.Time
	add := func(u int64, minutes int) {
		t := time.Unix(u, 0).UTC()
		if !t.Before(from) && t.Before(to) {
			out = append(out, [2]time.Time{t, t.Add(time.Duration(minutes) * time.Minute)})
		}
	}
	for u, minutes := range j.done[s] {
		add(u, minutes)
	}
	for u, r := range j.refused[s] {
		add(u, r.minutes)
	}
	return out
}

// standingRefusal is one series' intervals the journal holds refused and not since held, from an instant on.
type standingRefusal struct {
	series    Series
	intervals int
	oldest    time.Time
	code      string // the door's code for the oldest
}

// standing is, per series in a stable order, the intervals starting at or after from that a REFUSED batch covered
// and no HELD or DUPLICATE batch has covered since: what waits for -retry-refused (A4 §5.5).
func (j *journal) standing(from time.Time) []standingRefusal {
	var out []standingRefusal
	for s, m := range j.refused {
		sr := standingRefusal{series: s}
		for u, r := range m {
			t := time.Unix(u, 0).UTC()
			if _, held := j.done[s][u]; held || t.Before(from) {
				continue
			}
			sr.intervals++
			if sr.oldest.IsZero() || t.Before(sr.oldest) {
				sr.oldest, sr.code = t, r.code
			}
		}
		if sr.intervals > 0 {
			out = append(out, sr)
		}
	}
	sort.Slice(out, func(a, b int) bool { return out[a].series.String() < out[b].series.String() })
	return out
}

// unanchored is every held batch still to poll, oldest first, each once.
func (j *journal) unanchored() []entry {
	var out []entry
	seen := map[string]bool{}
	for _, e := range j.pending {
		if !j.anchored[e.IngestBatchID] && !seen[e.IngestBatchID] {
			seen[e.IngestBatchID] = true
			out = append(out, e)
		}
	}
	return out
}

// record appends the entry and folds it in. A write that fails stops the run: an answer the journal did not keep would
// be re-sent, which the door absorbs, but a refusal it did not keep would be re-sent every run.
func (j *journal) record(e entry) error {
	raw, err := json.Marshal(e)
	if err != nil {
		return err
	}
	if _, err := j.f.Write(append(raw, '\n')); err != nil {
		return fmt.Errorf("writing the journal: %w", err)
	}
	if err := j.f.Sync(); err != nil {
		return fmt.Errorf("syncing the journal: %w", err)
	}
	j.note(e)
	return nil
}

func (j *journal) Close() error {
	var err error
	if j.f != nil {
		err = j.f.Close()
	}
	if j.lock != nil {
		// Closing the descriptor releases the lock; the explicit unlock only says so first.
		err = errors.Join(err, syscall.Flock(int(j.lock.Fd()), syscall.LOCK_UN), j.lock.Close())
	}
	return err
}
