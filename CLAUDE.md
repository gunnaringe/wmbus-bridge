# wmbus-bridge: agent notes

wM-Bus receiver: rtl_sdr / rtl_tcp (C tools, run as processes) or
`wmbus-relay` (burst filter on the radio machine) -> Go C1/T1 demod ->
Kamstrup ELL/AES -> records -> MQTT (Home Assistant) + Prometheus + radio
health + last-telegram watchdog. Two binaries: `cmd/wmbus-bridge` (decoder)
and `cmd/wmbus-relay` (small, no key, for a radio machine such as a Pi).
Install and operation: docs/install.md.

- **Never write the AES key anywhere in the repo**, in commit messages, logs,
  tests or issues. It comes from Kamstrup (requested with the data on the
  meter's label) and lives in the owner's private backup. Pass it at runtime.
- **Test vectors use only public keys** (published examples from specs or
  other projects), never this meter's key or telegrams decrypted with it.
- **Home Assistant**: MQTT discovery (`homeassistant/...`), state on
  `wmbus-bridge/<id>/state`, availability `wmbus-bridge/<id>/availability`.
  The entity shape may change between versions; update
  `cmd/wmbus-bridge/discovery.go` and its test together. Radio health goes
  to `wmbus-bridge/<id>/radio`.
- **Deploy**: units in `deploy/`, steps in `docs/install.md`; keep them in
  step with the flags.
- **Checks**: `mise run check` (prek hooks on all files, vet, tests); install
  the hooks once with `prek install`. The `no-keys` hook
  (`tools/checksecrets`) refuses any 128-bit key outside
  `tools/checksecrets/public-keys.txt`, in files and commit messages, and
  never prints the key; `.secret-key-files` (gitignored) lists local key
  files whose key is refused in any spelling. Never weaken it to get a
  commit through. CI runs the same checks and builds the image. The demodulator's golden test
  must keep matching the C rtl-wmbus output in `internal/demod/testdata`, and
  the burst test must keep every frame of that sample. Changing the burst
  detector: verify live with `-burst-check` before deploying the relay.
  Speed: `go test -bench . ./internal/demod`.
- **No USB driver in Go** (removed 2026-12-17): the dongle is librtlsdr's job,
  through `internal/source` (supervised `rtl_sdr` process, `rtl_tcp` client).
  Keep it that way; do not link librtlsdr (cgo) or vendor a driver again.
- **Licence intent Apache-2.0**: building blocks are a port of rtl-wmbus's
  demodulator (BSD-2) and cB-Sigma/mbus (Apache-2.0); the GPL rtl-sdr tools
  are only run as separate programs. Do not
  port GPL code (wmbusmeters); use it only as a behavioural reference. Keep
  upstream licence notices with vendored/ported code.
- Never commit radio recordings (`*.iq`, `*.bin`); they may contain decryptable
  telegrams.
