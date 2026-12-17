# Installing wmbus-bridge

wmbus-bridge needs an RTL-SDR dongle within radio range of the meter, the
`rtl-sdr` tools (librtlsdr) to drive it, and the meter's AES key. There are
three ways to set it up:

- **One machine:** the dongle is plugged into the machine that runs
  wmbus-bridge (`-source rtl_sdr`). Simplest, if that machine is near the
  meter and fast enough (see below).
- **Relay + decoder (recommended for a small radio machine):** a small machine
  next to the meter runs `wmbus-relay`, which reads the dongle and sends only
  the bursts of signal; wmbus-bridge on another machine decodes them
  (`-source relay://HOST:1235`). About 0.1 Mbit/s on the network, about 20 %
  CPU on a Pi Zero W.
- **rtl_tcp + decoder:** the small machine runs the stock `rtl_tcp` and sends
  the whole stream (`-source rtl_tcp://HOST:1234`). Needs nothing of ours on
  the radio machine, but costs 26 Mbit/s non-stop. Useful for debugging and
  for comparing with the relay (`-burst-check`, below).

A container image with both programs and the rtl-sdr tools is published as
`ghcr.io/gunnaringe/wmbus-bridge` (see "Container" below).

## Which machine can decode?

wmbus-bridge processes 1.6 million samples per second. On one x86 core that is
about 7 % of the core. A Raspberry Pi Zero W (v1, ARMv6) is far too slow: even
cleaned up it kept 47 % of the samples and decoded 1 of 5 telegrams. A Zero 2
W or anything newer should keep up, but measure (`wmbus_radio_sample_rate_hz`
must stay near 1.6e6). As a radio machine running only `wmbus-relay` or
`rtl_tcp`, even the Zero W is fine.

## How the relay filters

A meter transmits for about 10 ms every 96 s; the rest of the stream is
noise. `wmbus-relay` measures the power of every block of 256 samples (160 µs),
follows the noise floor, and starts a burst when a block is 1.5 times above it
(`-ratio`). It sends 5 ms before and after each burst, and a status message
(sample rate, noise level, tuner) every 10 s, so the decoder still reports a
dead or missing radio. On the live meter this keeps about 0.3-0.5 % of the
stream (10-15 KB/s), with every telegram.

To check that the filter keeps every telegram on your radio, run the bridge
on the full stream (`rtl_sdr` or `rtl_tcp`) with `-burst-check`: it also
demodulates only what the relay would send, and logs a line every minute
(`frames_full`, `frames_burst`, `missed`) plus a warning for each telegram
the filtered path misses.

## 1. The rtl-sdr tools (the machine with the dongle)

```sh
sudo apt install rtl-sdr
```

On Debian, Ubuntu and Raspberry Pi OS this package also installs a udev rule
that gives the `plugdev` group access to the dongle, and its librtlsdr
detaches the kernel's DVB-T driver (`dvb_usb_rtl28xxu`) when it opens the
dongle. Check it with the dongle plugged in:

```sh
rtl_test -t          # should print "Found ... tuner"
```

If you see `usb_claim_interface error -6`, another program holds the dongle
(an old `rtl_tcp`/`rtl_sdr`, wmbusmeters, or the DVB driver). Stop it, or
blacklist the driver for good:

```sh
echo 'blacklist dvb_usb_rtl28xxu' | sudo tee /etc/modprobe.d/blacklist-rtl-dvb.conf
```

librtlsdr supports the RTL2832U with E4000, FC0012, FC0013, FC2580, R820T/R820T2
and R828D tuners. The RTL-SDR Blog V4 needs the `rtl-sdr-blog` fork of the
tools instead of the distribution package.

### Check that the dongle receives anything

A dongle can be detected and stream at full rate and still hear nothing (dead
front end, loose antenna). Record a moment
at the meter's frequency and look at the spread of the values:

```sh
rtl_sdr -f 868950000 -s 1600000 -n 1600000 /tmp/x.cu8
od -An -tu1 -v /tmp/x.cu8 | tr -s ' ' '\n' | sort -n | uniq -c | sort -rn | head
rm /tmp/x.cu8
```

Only 127 and 128 means the dongle is dead. A working one shows a spread of
values (tens of different ones). wmbus-bridge checks this all the time; see
"Radio health" below.

## 2. Radio machine: wmbus-relay (or rtl_tcp)

Only for the relay or rtl_tcp setup. Build the relay for the radio machine
(`GOARM=6` for a Pi Zero W, `GOARCH=arm64` for a Zero 2 W or newer):

```sh
CGO_ENABLED=0 GOOS=linux GOARCH=arm GOARM=6 go build -trimpath -ldflags -s -o wmbus-relay ./cmd/wmbus-relay
scp wmbus-relay deploy/wmbus-relay.service pi:/tmp/
```

On the radio machine:

```sh
sudo install -m 755 /tmp/wmbus-relay /usr/local/bin/
sudo install -m 644 /tmp/wmbus-relay.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now wmbus-relay
journalctl -u wmbus-relay -f   # "relay listening", "radio samples flowing", "radio ok"
```

Optional settings go in `/etc/default/wmbus-relay`, for example
`WMBUS_RELAY_ARGS="-gain 19.2 -listen :1235"` (`wmbus-relay -help` lists
them). The relay needs no key and no MQTT; it never decodes anything.

For rtl_tcp instead, install `deploy/rtl-tcp.service` the same way (it runs
`/usr/bin/rtl_tcp`). Only one of them can hold the dongle at a time:

```sh
sudo systemctl disable --now rtl-tcp && sudo systemctl enable --now wmbus-relay
```

Neither the relay (port 1235) nor rtl_tcp (port 1234) has authentication:
anyone who reaches the port can listen to the radio, and rtl_tcp also lets
them retune it. Keep them on the home LAN; to allow only the decoder,
firewall the port, for example `ufw allow from DECODER_IP to any port 1235
proto tcp` plus a default deny.

If wmbusmeters or another program used the dongle before, disable it; only
one program can hold the dongle.

The relay also watches the radio: after `-flat-restart` (5 min) of flat
signal it restarts `rtl_sdr`, which often brings a stuck dongle back.

### Keeping a small radio machine lean

On a Pi Zero W, turning these off leaves the CPU to the radio: Bluetooth (`dtoverlay=disable-bt` in `/boot/firmware/config.txt`,
`bluetooth`, `hciuart`), audio (`dtparam=audio=off`), `ModemManager`,
`triggerhappy`, swap on the SD card (`dphys-swapfile`), and the
`apt-daily`, `apt-daily-upgrade` and `man-db` timers. The journal is kept in
RAM (`/etc/systemd/journald.conf.d/volatile.conf`: `Storage=volatile`,
`RuntimeMaxUse=16M`) to spare the SD card, and Wi-Fi power saving is off
(`nmcli con modify <wifi> 802-11-wireless.powersave 2`).

## 3. Decoder: wmbus-bridge

Build (Go, see `go.mod` for the version) and install the binary. It is a
single static binary; build it for the target:

```sh
CGO_ENABLED=0 go build -trimpath -o wmbus-bridge ./cmd/wmbus-bridge     # this machine
CGO_ENABLED=0 GOOS=linux GOARCH=arm64 go build -trimpath -o wmbus-bridge ./cmd/wmbus-bridge
sudo install -m 755 wmbus-bridge /usr/local/bin/
```

The key: 32 hex digits, from Kamstrup (requested with the data on the meter's
label; see the README). Root-only, never in git:

```sh
sudo install -d -m 700 /etc/wmbus-bridge
sudo sh -c 'cat > /etc/wmbus-bridge/key'      # paste the key, then Ctrl-D
sudo chmod 400 /etc/wmbus-bridge/key
```

Settings and the unit:

```sh
sudo install -m 644 deploy/wmbus-bridge.default /etc/default/wmbus-bridge
sudoedit /etc/default/wmbus-bridge            # meter id, source (relay://...), MQTT broker
sudo install -m 644 deploy/wmbus-bridge.service /etc/systemd/system/
sudo systemctl daemon-reload
sudo systemctl enable --now wmbus-bridge
journalctl -u wmbus-bridge -f
```

What you should see within a few minutes:

```
msg="mqtt connected" broker=tcp://mqtt.lan:1883
msg=radio source="relay radio.lan:1235" tuner="Fitipower FC0012"
msg="radio samples flowing"
msg="compact frame before any full frame; waiting for a full frame"
msg=reading total_m3=606.191 flow_m3h=0 status=OK frame=full rssi=139
```

The meter sends about every 96 s. Most telegrams are compact, and those can
only be read after one full telegram has taught the bridge their format; that
can take several minutes. The learned formats are kept in
`/var/lib/wmbus-bridge` (with `DynamicUser`, really
`/var/lib/private/wmbus-bridge`), so later restarts read compact telegrams at
once. When moving the bridge to another machine, copy
`formats-<id>.json` along to skip the wait.

## Container

The image `ghcr.io/gunnaringe/wmbus-bridge` (linux/amd64 and linux/arm64)
holds `wmbus-bridge`, `wmbus-relay` and the rtl-sdr tools, and runs as uid
65532. Tags: `main`, `main-<timestamp>-<sha>` for every push to main, and
`vX.Y.Z` for releases. The decoder with a relay source needs no USB access:

```sh
podman run -d --name wmbus-bridge -p 9101:9101 \
  -v /etc/wmbus-bridge/key:/key:ro -v wmbus-state:/state \
  ghcr.io/gunnaringe/wmbus-bridge:main \
  -meter-id 12345678 -key-file /key -state-dir /state \
  -source relay://radio.lan:1235 -mqtt tcp://mqtt.lan:1883
```

The key file must be readable by uid 65532 (for example a Kubernetes secret
mounted with `defaultMode: 0440` and `fsGroup: 65532`).

## Radio health

Besides the meter's readings, the bridge watches the radio itself:

| Problem | What the bridge does |
|---|---|
| `rtl_sdr` exits (dongle unplugged, busy, missing) | restarts it with backoff (2 s up to 1 min), logs rtl_sdr's last error lines |
| `rtl_tcp` or relay connection fails or drops | reconnects with the same backoff |
| no samples for 10 s (stuck process or connection; 30 s for a relay, which sends status every 10 s) | kills or drops it and starts again |
| flat signal (dongle or antenna dead) | logs "radio problem", sets "Radio problem" on in Home Assistant, restarts the radio every `-flat-restart` (5 min) |
| fewer samples than 1.6 M/s (slow CPU or network) | logs a warning; "Radio data received" in HA drops below 100 % |
| no telegram from the meter for `-stale` (15 min) | exits; systemd starts it again |

In Home Assistant these are diagnostic entities on the "Water meter" device:
Radio problem, Radio noise level and Radio data received. In Prometheus:
`wmbus_radio_ok`, `wmbus_radio_level`, `wmbus_radio_sample_rate_hz`,
`wmbus_source_up`, `wmbus_source_restarts_total{reason}` and
`wmbus_radio_tuner_info{tuner}`.

Typical values: a working dongle has a noise level of roughly 5 to 30 (an FC0012
stick at 868.95 MHz showed 24); a dead one 0.5. The threshold is
`-min-level` (default 1).

## Updating

```sh
git pull && CGO_ENABLED=0 go build -trimpath -o wmbus-bridge ./cmd/wmbus-bridge
sudo install -m 755 wmbus-bridge /usr/local/bin/ && sudo systemctl restart wmbus-bridge
```

## Removing

```sh
sudo systemctl disable --now wmbus-bridge     # decoder
sudo systemctl disable --now wmbus-relay      # radio machine (or rtl-tcp)
```

The retained MQTT messages stay on the broker; Home Assistant keeps the device
until it is deleted there (MQTT integration → device → delete).
