package main

// THE EXPORT-PROFILE SEAM (A4 §5.5, decision-log E350; roadmap, *The reference connector reads no head-end's native
// export and no MultiSpeak/MDMS pull*). A profile reads one head-end's own export format, as the head-end writes it,
// and emits serial-keyed intervals into the same device map and batch builder as the `file` source. It is named by
// `-source <name>` and reads the path `-file` names. A profile is a real source, not a stand-in: it is declared
// nowhere and admitted on mainnet.
//
// NO PROFILE IS BUILT. The first waits on the Path A metering operator's sample export. THE DECISION POINT, when the
// sample arrives, is to triage it against A4 §5.5's profile rules:
//
//   - it fits: write profile_<name>.go — a type implementing exportProfile, registered in `profiles` by an init — and
//     golden-file tests from the sample, including a repeated local hour, an end-stamped interval, an unknown event
//     code and a register that disagrees with the energy;
//   - it does not, but the operator can write Carboni's interchange CSV under the meter_serial header: no profile is
//     needed, and `-source file` reads it;
//   - it carries no per-interval register, or cannot be parsed: no profile can be written (the register comes from the
//     source, never from the gateway), and the question goes back to the operator.
//
// What every profile must hold to (A4 §5.5), as the sample is judged against it:
//
//  1. it names each meter by its serial — never by an identifier of the operator's own, which would need a second
//     mapping with no live-registration check;
//  2. it states each interval by its START, in UTC: an export that stamps the end of each capture period is converted,
//     and a local time with no offset is refused unless the profile knows the zone and the instant is unambiguous —
//     a local hour that repeats when daylight saving ends is refused at the source, never guessed;
//  3. it carries the meter's cumulative register at each interval's end, in whole Wh; runs() refuses an hour whose
//     register does not advance by its energy;
//  4. its values are primary-side, the transformers' ratios applied by the head-end, as the operator confirms in
//     writing — recorded in the profile's header comment, because the profile cannot detect a missing multiplier;
//  5. it maps the head-end's event and status codes to ESTIMATED, TAMPER_EVENT and CLOCK_DRIFT by a table agreed with
//     the operator, whose flags it signs: anything a meter-data system substituted or validated is ESTIMATED, an
//     interval the meter did not record is a gap and never a flag, and an UNKNOWN CODE refuses that interval's hour at
//     the source;
//  6. a bidirectional meter's import and export channels are two series;
//  7. it reads only complete files — the operator writes each export under a temporary name and renames it — and
//     ignores names that are not its own extension, so a half-written file never refuses the run;
//
// and, like `file`, it refuses what it cannot read by file and line.

// exportProfile is one head-end export format.
type exportProfile interface {
	// Open reads the export at path, whole, once per run. Its Source names each meter by serial: the gateway passes
	// it through the device map whatever KeyedBySerial says.
	Open(path string) (Source, error)
}

// profiles is every export profile the build carries, by the name -source takes. None is built yet (above).
var profiles = map[string]exportProfile{}
