// Package relay carries bursts of I/Q from a radio machine to the decoder.
//
// The radio machine (wmbus-bridge relay) detects bursts (internal/burst) and
// serves them over TCP to any number of decoders (wmbus-bridge -source
// relay://host:port). Between bursts it sends a status message every 10 s, so
// the decoder still knows whether the radio is alive.
//
// Wire format, relay to decoder only: the hello "WMBR" + version byte, then
// messages of one type byte, a big-endian uint32 length and the payload:
//
//	'B' a burst: raw unsigned 8-bit I/Q at 1.6 Msps
//	'S' status: JSON (Status)
package relay

import (
	"bufio"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
)

const (
	magic   = "WMBR"
	version = 1

	typeBurst  = 'B'
	typeStatus = 'S'

	maxMessage = 16 << 20 // a burst is at most 0.5 s (1.6 MB); anything bigger is corrupt
)

// Status describes the radio over the last interval.
type Status struct {
	Seconds  float64 `json:"seconds"`   // length of the interval
	Samples  uint64  `json:"samples"`   // complex samples read from the dongle
	Level    float64 `json:"level"`     // noise level (std dev of raw bytes)
	Floor    float64 `json:"floor"`     // detector noise floor, same units
	Bursts   uint64  `json:"bursts"`    // bursts found
	Dropped  uint64  `json:"dropped"`   // bursts this client lost (too slow)
	Tuner    string  `json:"tuner"`     // as reported by rtl_sdr
	SourceUp bool    `json:"source_up"` // samples flowing from rtl_sdr
	Restarts uint64  `json:"restarts"`  // radio source restarts since the relay started
}

// SampleRate in complex samples per second.
func (s Status) SampleRate() float64 {
	if s.Seconds <= 0 {
		return 0
	}
	return float64(s.Samples) / s.Seconds
}

func writeHello(w io.Writer) error {
	_, err := w.Write(append([]byte(magic), version))
	return err
}

func readHello(r io.Reader) error {
	var h [5]byte
	if _, err := io.ReadFull(r, h[:]); err != nil {
		return fmt.Errorf("relay hello: %w", err)
	}
	if string(h[:4]) != magic {
		return errors.New("not a wmbus-bridge relay")
	}
	if h[4] != version {
		return fmt.Errorf("relay protocol version %d, want %d", h[4], version)
	}
	return nil
}

func writeMsg(w io.Writer, typ byte, payload []byte) error {
	var hdr [5]byte
	hdr[0] = typ
	binary.BigEndian.PutUint32(hdr[1:], uint32(len(payload)))
	if _, err := w.Write(hdr[:]); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

// readMsg reads one message; buf is reused when large enough.
func readMsg(r *bufio.Reader, buf []byte) (byte, []byte, error) {
	var hdr [5]byte
	if _, err := io.ReadFull(r, hdr[:]); err != nil {
		return 0, nil, err
	}
	n := binary.BigEndian.Uint32(hdr[1:])
	if n > maxMessage {
		return 0, nil, fmt.Errorf("relay message of %d bytes", n)
	}
	if cap(buf) < int(n) {
		buf = make([]byte, n)
	}
	buf = buf[:n]
	if _, err := io.ReadFull(r, buf); err != nil {
		return 0, nil, err
	}
	return hdr[0], buf, nil
}

func encodeStatus(s Status) []byte {
	b, _ := json.Marshal(s)
	return b
}
