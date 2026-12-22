# The interchange CSV

This is the file your head-end system or export job writes for the gateway to read. The gateway signs what it reads
and sends it to Carboni. This page says how to write a file the gateway accepts.

## A minimal example

```csv
meter_serial,direction,interval_start,interval_minutes,wh,register_end_wh,flags
SN-TEST-0001,EXPORT,2026-12-01T08:00:00Z,60,18250,48232000,
SN-TEST-0001,EXPORT,2026-12-01T09:00:00Z,60,24100,48256100,
SN-TEST-0001,EXPORT,2026-12-01T10:00:00Z,60,27930,48284030,CLOCK_DRIFT
SN-TEST-0002,IMPORT,2026-12-01T08:00:00Z,60,3120,9805234,
```

Each row is one meter, one direction and one interval. More complete files are in [`examples/`](#the-example-files).

## The two headers

The first line must be one of these, exactly:

| Header | Use it when |
|---|---|
| `meter_serial,direction,interval_start,interval_minutes,wh,register_end_wh,flags` | You know your meters by their serial numbers. This is the usual case. |
| `meter_id,direction,interval_start,interval_minutes,wh,register_end_wh,flags` | You already hold the device codes Carboni gave each meter at registration. |

- Write the header byte for byte: lower case, no spaces, no quotes.
- Save the file as plain UTF-8 **without** a byte-order mark. A mark before the header makes it unreadable.
- With the serial header, the gateway turns each serial into a device code through the [device map](#the-device-map).

## The columns

| Column | Meaning | Format | Example | Required |
|---|---|---|---|---|
| `meter_serial` | The meter's serial number | Text | `SN-TEST-0001` | Yes, under the serial header |
| `meter_id` | The meter's Carboni device code | Upper-case letters and digits in groups joined by single hyphens | `EG-TEST-F01-M01` | Yes, under the device-code header |
| `direction` | Which way the energy flowed | `EXPORT` or `IMPORT` | `EXPORT` | Yes |
| `interval_start` | When the interval **began**, in UTC | Date and time ending in `Z`, whole seconds | `2026-12-01T08:00:00Z` | Yes |
| `interval_minutes` | How long the interval is | A whole number that divides 60 | `60`, `15`, `10` | Yes |
| `wh` | Energy in this interval | Whole watt-hours, zero or more | `18250` | Yes |
| `register_end_wh` | The meter's cumulative register at the interval's **end** | Whole watt-hours | `48232000` | Yes |
| `flags` | What the meter or head-end reported about this interval | Empty, or flags joined by `\|` | `CLOCK_DRIFT` | Column yes; value may be empty |

Every row has all seven columns. Keep the trailing comma when `flags` is empty.

### `direction`

| Value | Meaning |
|---|---|
| `EXPORT` | Energy leaving the site through the meter, such as a solar array's output. |
| `IMPORT` | Energy entering the site through the meter, such as a factory's consumption. |

A two-way meter has two channels. Write each as its own rows: one set `EXPORT`, one set `IMPORT`.

### `interval_start` and `interval_minutes`

- Always the **start** of the interval. If your head-end stamps the end, subtract the interval length.
- Always UTC, ending in `Z`. `2026-12-01T10:00:00Z` is 12:00 in Cairo in winter.
- Never a local time, and never an offset such as `+02:00`.
- Allowed lengths are those that divide 60: 1, 2, 3, 4, 5, 6, 10, 12, 15, 20, 30 or 60.
- The start sits on the interval's own grid. A 15-minute interval starts at :00, :15, :30 or :45.
- A ten-minute export is six rows per meter per hour.

### `wh` and `register_end_wh`

- Both in whole **watt-hours**. Not kilowatt-hours, and no decimal point.
- `register_end_wh` is the cumulative register of that direction's channel, read at the interval's end.
- The gateway checks the two against each other. For back-to-back intervals of one meter and direction:
  `register_end_wh` = the previous row's `register_end_wh` + this row's `wh`.
- `wh` may be zero. It may not be negative.
- Values must already be primary-side, with transformer ratios applied. The gateway cannot detect a missing multiplier.

### `flags`

| Flag | When to set it |
|---|---|
| `ESTIMATED` | The value was estimated, substituted or filled in, not read from the meter. |
| `TAMPER_EVENT` | The meter or head-end reported a tamper event for this interval. |
| `CLOCK_DRIFT` | The meter's clock was reported out of step during this interval. |

- Leave the field empty when none applies.
- Join several with `|`, for example `TAMPER_EVENT|CLOCK_DRIFT`. Order does not matter.
- Each flag at most once per row. Any other word is refused.
- An `ESTIMATED` reading is rejected by Carboni, so its hour earns no certificate.
- What Carboni decides for `TAMPER_EVENT` and `CLOCK_DRIFT` is not specified in this repository.
- An interval the meter did not record is **not** a flag. Leave the row out (see [Missing intervals](#missing-intervals)).

## File rules

### Writing the file

- Give the gateway one file, or a directory. In a directory it reads every `*.csv` file, in name order.
- All files in one directory use the same header. Mixing the two headers refuses the run.
- Write each file under a temporary name, then rename it to `.csv`. The gateway then never reads a half-written file.
- Rows may be in any order. The gateway sorts them.

### Repeated rows

- The same row twice, identical in every column, counts once. This holds across files too.
- The same meter, direction and `interval_start` with any column different is refused.

### Missing intervals

- Leave out an interval you do not have. Never write it as zero and never estimate it.
- The gateway sends the intervals around the gap as separate batches.
- When the missing row arrives later, the gateway sends it on its own.

### When the gateway sends

- You choose a period with `-period`: `hour`, `12h` or `day`, aligned to UTC.
- A period is sent once it has ended, and either every interval is present or `-settle` has passed.
- For `12h` and `day`, set `-settle` to the time by which your export has landed.
- Each run also sends any older period not yet sent, back to a limit Carboni sets. The gateway reads that limit
  from Carboni on every run.
- A row older than that limit is never sent.

### Rows already sent

- The gateway keeps a journal and does not send an interval twice.
- If a later file changes an interval already sent, the gateway does not send it again. It does not report the
  difference either. Correcting a reading already sent is not done through this file.

## The device map

The device map links each serial to the device code Carboni registered for it.

- **You never write it.** Carboni builds it as your meters are registered.
- **The gateway fetches it** from Carboni at the start of every run (`-device-map-url`), over the same secure
  connection it sends readings on.
- **A saved copy is optional**, for two cases only: a dry run without that connection, or a host that cannot reach
  Carboni's ingest address. Pass it with `-device-map FILE`, as Carboni's own answer or in this CSV form, such as
  [`examples/device-map.csv`](../examples/device-map.csv):

```csv
device_id,physical_serial,direction,accepts_from
EG-TEST-F01-M01,SN-TEST-0001,EXPORT,2026-11-01T00:00:00Z
```

| Column | Meaning |
|---|---|
| `device_id` | The device code Carboni registered |
| `physical_serial` | The serial, in its normal form (see below) |
| `direction` | What the meter is registered to measure: `EXPORT`, `IMPORT` or `BIDIRECTIONAL` |
| `accepts_from` | The first instant Carboni accepts readings for this registration |

- Serials are matched after trimming spaces and upper-casing the letters a–z. `sn-test-0001` matches `SN-TEST-0001`.
- One meter spelt two ways in one export, such as `sn-1` and `SN-1`, is refused. Write each meter one way.
- A serial not in the map: none of its rows are sent, and the run ends with exit status `2`.
- A direction the registration does not cover is treated the same way.
- Rows before `accepts_from` are skipped. They are logged, not refused.

## When something is refused

| What happened | What the gateway does |
|---|---|
| A row it cannot read (bad date, unknown flag, wrong column count, conflicting repeat) | Names the file and line. Signs and sends nothing from any file. Exits `1`. |
| A register that does not advance by `wh`, or a negative `wh` | Refuses that hour of that meter. Sends the rest. Exits `2`. |
| A serial not in the device map | Sends nothing for that serial. Sends the rest. Exits `2`. |
| Carboni refuses a batch | Records it in the journal and does not resend it on its own. Exits `2`. Fix the cause, then run with `-retry-refused`. |

Exit status `2` means a person should look. The log line names the meter, the hour and the reason.

## Common mistakes

| Mistake | What the gateway does |
|---|---|
| Local time, or `+02:00`, instead of UTC with `Z` | Refuses the file at that line. |
| The interval's end time instead of its start | The file reads, but every reading lands one interval late. The gateway cannot tell. |
| kWh instead of Wh | A decimal such as `18.25` is refused at that line. Whole kWh are read as Wh: 1,000 times too small, and the gateway cannot tell. |
| An interval length that does not divide 60, such as `7` or `45` | Refuses the file at that line. |
| A start off its grid, such as `08:05` for a 15-minute interval | Refuses the file at that line. |
| A half-written file read mid-export | The run may fail on the cut-off row, or send only part of the data. Write under a temporary name and rename. |
| A byte-order mark, or spaces in the header | Refuses the file: the header does not match. |
| A missing interval written as `0` | Sent as a real zero reading, unless the register check catches it. Leave the row out instead. |
| A serial Carboni has not registered | That serial is not sent. The run exits `2`. |

## The example files

| File | What it shows |
|---|---|
| [`hourly-by-serial.csv`](../examples/hourly-by-serial.csv) | Two meters, one `EXPORT` and one `IMPORT`, four hours each, one flagged interval |
| [`ten-minute-by-serial.csv`](../examples/ten-minute-by-serial.csv) | The same two meters over one hour of ten-minute intervals: six rows each |
| [`hourly-by-device-code.csv`](../examples/hourly-by-device-code.csv) | The device-code header, for a source that already holds Carboni's codes |
| [`device-map.csv`](../examples/device-map.csv) | Optional: a saved copy of Carboni's device map for the two serials above, for a dry run. In normal running the gateway fetches the map from Carboni |

Each file is a separate example. Do not point the gateway at the whole `examples/` directory: it mixes both headers.
All serials and codes are made up. `cmd/gateway/examples_test.go` reads every example through the gateway's own
readers, so they stay correct.

## Where these rules come from

The gateway's source cites the Carboni Green specification by identifier. These rules are from `A4 §5.5` (the
gateway), `A4 §5.3` (what Carboni checks on arrival), `A4 §5.6` (the device map), `A2 §3.1` (the flags) and
`BR-DEV-06` (how flags become Carboni's verdict). [SPEC-REFERENCES.md](../SPEC-REFERENCES.md) says what each names.
The CSV reader is `cmd/gateway/file.go`.
