# Security policy

## Reporting a vulnerability

Report privately through this repository's **Security** tab (*Report a vulnerability*). Do not open a public issue for a
security bug.

## What counts

- The gateway signing or sending anything other than what its source states: a reading, a flag, a register or a span
  that differs from the export it read.
- The gateway using its signing key for anything but a batch head, sending the key or a batch secret anywhere, or
  writing either to its journal or its log.
- A stand-in (the simulator source, the development key) running against a mainnet registry.
- A crafted export file, device map, scheme read or door answer that makes the gateway panic, hang, or sign a batch
  it should have refused at the source.

A defect in the registry itself is out of scope here. Report it to the registry's operator.
