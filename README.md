# wmbus-bridge

Reads a water meter over wireless M-Bus with a cheap RTL-SDR dongle and
publishes the readings to Home Assistant (MQTT discovery) and Prometheus.
Built for the Kamstrup flowIQ 2200 (C1 mode, AES-encrypted); see
[What it reads](#what-it-reads).

Two programs:

- **`wmbus-bridge`** demodulates, decrypts and publishes. About 7 % of one x86
  core.
- **`wmbus-relay`** (optional) runs on a small machine next to the meter, such
  as a Raspberry Pi Zero W. It keeps only the bursts of radio signal and sends
  them to the bridge: about 10 KB/s instead of the 26 Mbit/s raw stream, and
  no key on the small machine.

Install and operation: [docs/install.md](docs/install.md).

## How it works

The dongle is driven by the standard rtl-sdr tools (librtlsdr), which know
every common RTL2832U tuner; everything after the raw samples is Go (no cgo):

| Stage | Package | Source |
|---|---|---|
| Radio: 868.95 MHz, 1.6 Msps, from a local `rtl_sdr` process, a remote `rtl_tcp` server or a `wmbus-relay`, supervised (restart, stall and dead-signal detection) | `internal/source` | rtl-sdr tools ([osmocom](https://osmocom.org/projects/rtl-sdr)), run as separate programs |
| Relay: burst detection on the radio machine, bursts + status over TCP | `cmd/wmbus-relay`, `internal/burst`, `internal/relay` | |
| Demodulation: FSK discriminator, run-length and time-2 clock recovery, T1 (3-of-6) and C1 (frame A/B), block CRCs | `internal/demod` | Go port of [rtl-wmbus](https://github.com/xaelsouth/rtl-wmbus) (BSD-2-Clause) |
| Kamstrup ELL (CI 0x8D, AES-128-CTR), full/compact frames (CI 0x78/0x79), data records | `internal/meter` | [cB-Sigma/mbus](https://github.com/cB-Sigma/mbus) (Apache-2.0) |
| MQTT with Home Assistant discovery, Prometheus, watchdog | `cmd/wmbus-bridge` | |

Compact frames (frequent) can only be read with the format learned from a
full frame (rarer). The learned formats are saved in `-state-dir`, so a
restart does not lose readings until the next full frame.

The radio is watched as well as the meter: `rtl_sdr` is restarted when it
exits, stalls or delivers a flat signal (a dead dongle or antenna still
streams at full rate, but every sample sits at 127/128, which otherwise goes
unnoticed for months), and the bridge exits when the meter has been silent for
`-stale` (default 15 min), so the service manager starts it fresh.

## Running

```
wmbus-relay                                       # on the machine with the dongle
wmbus-bridge -meter-id 12345678 -key-file /etc/wmbus-bridge/key \
  -source relay://radio.lan:1235 -mqtt tcp://mqtt.lan:1883
```

- `-source rtl_sdr` (default) runs `rtl_sdr` for a dongle on this machine
  (`-device` index or serial, `-gain` dB, `-ppm`); `-source relay://HOST:PORT`
  reads a `wmbus-relay`; `-source rtl_tcp://HOST:PORT` reads a stock `rtl_tcp`
  (full stream). All need the `rtl-sdr` package where the dongle is.
- `-burst-check` compares, on a full stream, what the relay would keep with
  what the full demodulator finds.
- `-source file:PATH` or `-source stdin` reads recorded I/Q (unsigned 8-bit,
  1.6 Msps at 868.95 MHz); `-record PATH` saves the live I/Q. Recordings may
  contain your meter's telegrams: keep them out of git (the hooks refuse them).
- Container image: `ghcr.io/gunnaringe/wmbus-bridge` (amd64, arm64; both
  programs and the rtl-sdr tools). Binaries for a `v*` tag, including ARMv6
  for a Pi Zero W, are on the releases page.
- systemd units are in `deploy/`; step by step in [docs/install.md](docs/install.md).

### CPU

The demodulator handles about 23 Msps on one x86 core, roughly 14x real time
(`go test -bench . ./internal/demod`); the C rtl_wmbus does the same work about
20 % faster. A Pi Zero W (v1) is far too slow to decode (it kept 47 % of the
samples), but fine as a radio machine running `wmbus-relay` (about 30 % of its
CPU, most of it reading the dongle).

## What it reads

- **Radio, relay, demodulator:** any wireless M-Bus meter in T1 or C1 mode at
  868.95 MHz. Not S1 (868.3 MHz), 169 MHz or 433 MHz.
- **Decoding:** one meter per bridge (`-meter-id`, `-key-file`); other meters'
  telegrams are counted and skipped. Decryption is Kamstrup's ELL scheme
  (AES-128-CTR); the readings and Home Assistant entities are those of a
  Kamstrup water meter (flowIQ 2200, Multical 21). Other makes or meter types
  need their own mapping.

## Home Assistant

MQTT discovery (prefix `homeassistant`) creates one device (default name
"Water meter") with:

- sensors: Total (m³, `device_class: water`, `total_increasing`, for the Energy
  dashboard), Month start, Flow, Max flow last month, min/max water
  temperature, min ambient temperature; diagnostic: Last telegram, Signal, Status
- binary sensors: Leak, Burst, Dry, Reverse flow
- radio health (diagnostic): Radio problem, Radio noise level, Radio data received

State is one retained JSON message on `wmbus-bridge/<id>/state`, radio health
on `wmbus-bridge/<id>/radio` (every minute and on change); availability
is `wmbus-bridge/<id>/availability` (`online`/`offline`, with a last will).

## Prometheus

`/metrics` on `-listen` (default `:9101`), `/healthz` (503 when the meter has
been silent for `-stale`):

| Metric | Meaning |
|---|---|
| `wmbus_meter_total_m3`, `wmbus_meter_flow_m3h`, `wmbus_meter_target_m3` | readings |
| `wmbus_meter_temperature_celsius{kind}`, `wmbus_meter_status{flag}` | temperatures, info codes |
| `wmbus_last_telegram_timestamp_seconds` | alert on `time() - this > 900` |
| `wmbus_telegrams_total{result}` | decoded, other_meter, format_unknown, error (wrong key) |
| `wmbus_frames_total{mode,crc,algorithm}` | everything the radio hears |
| `wmbus_radio_ok`, `wmbus_radio_level`, `wmbus_radio_sample_rate_hz` | radio alive, not flat, keeping up (1.6e6) |
| `wmbus_source_up`, `wmbus_source_restarts_total{reason}`, `wmbus_radio_tuner_info{tuner}` | radio source supervision |
| `wmbus_iq_samples_total` | samples processed |
| `wmbus_mqtt_connected`, `wmbus_mqtt_publish_errors_total` | MQTT health |

## The encryption key

The meter encrypts its telegrams with a meter-specific AES-128 key. The key is
not on the meter: Kamstrup (or the water utility) provides it for the
identification printed on the meter's label. Pass it at runtime
(`-key-file`, or the `WMBUS_KEY` environment variable).

The repository refuses keys: the git hooks (prek, below) and CI reject any
AES-key-shaped string that is not a listed public test key, in files and in
commit messages, and radio recordings. On a machine that holds real keys,
list their files in `.secret-key-files` (gitignored) to also catch them in
any formatting.

## Development

```
mise install          # go and prek, in the versions CI uses
prek install          # hooks: checks on commit and commit message, tests on push
mise run check        # everything CI checks
```

## Licence

Apache-2.0, see [LICENSE](LICENSE) and [NOTICE](NOTICE). No code is ported
from GPL projects such as wmbusmeters; it is used only as a behavioural
reference, and its published test telegrams as test data.
