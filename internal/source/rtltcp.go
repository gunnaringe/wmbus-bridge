package source

import (
	"bufio"
	"context"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"math"
	"net"
	"time"
)

// RTLTCP reads samples from an rtl_tcp server (for example a small Pi next
// to the meter) and sets the radio up over the rtl_tcp command protocol, so
// all settings live here and not in the server's command line.
type RTLTCP struct {
	Addr        string // host:port
	FrequencyHz uint32
	SampleRate  uint32
	GainDB      float64 // <= 0 means automatic gain
	PPM         int
}

func (r *RTLTCP) Name() string { return "rtl_tcp " + r.Addr }

// rtl_tcp commands: one byte, then a big-endian uint32 parameter.
const (
	cmdFrequency  = 0x01
	cmdSampleRate = 0x02
	cmdGainMode   = 0x03 // 0 automatic, 1 manual
	cmdGain       = 0x04 // tenths of a dB
	cmdPPM        = 0x05
)

// Tuner names in librtlsdr's enum order, as sent in the rtl_tcp header.
var tcpTuners = []string{"unknown", "Elonics E4000", "Fitipower FC0012", "Fitipower FC0013", "FCI FC2580", "Rafael Micro R820T", "Rafael Micro R828D"}

func (r *RTLTCP) commands() [][5]byte {
	cmd := func(c byte, v uint32) [5]byte {
		var b [5]byte
		b[0] = c
		binary.BigEndian.PutUint32(b[1:], v)
		return b
	}
	out := [][5]byte{cmd(cmdSampleRate, r.SampleRate), cmd(cmdFrequency, r.FrequencyHz)}
	if r.PPM != 0 {
		out = append(out, cmd(cmdPPM, uint32(int32(r.PPM))))
	}
	if r.GainDB > 0 {
		out = append(out, cmd(cmdGainMode, 1), cmd(cmdGain, uint32(math.Round(r.GainDB*10))))
	} else {
		out = append(out, cmd(cmdGainMode, 0))
	}
	return out
}

func (r *RTLTCP) Stream(ctx context.Context, sink func([]byte), info func(k, v string)) error {
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", r.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	var hdr [12]byte
	if _, err := io.ReadFull(conn, hdr[:]); err != nil {
		return fmt.Errorf("rtl_tcp header: %w", err)
	}
	if string(hdr[:4]) != "RTL0" {
		return errors.New("not an rtl_tcp server (bad header)")
	}
	conn.SetReadDeadline(time.Time{})
	if t := binary.BigEndian.Uint32(hdr[4:8]); int(t) < len(tcpTuners) {
		info("tuner", tcpTuners[t])
	}
	for _, c := range r.commands() {
		if _, err := conn.Write(c[:]); err != nil {
			return fmt.Errorf("rtl_tcp command: %w", err)
		}
	}

	br := bufio.NewReaderSize(conn, 256*1024)
	buf := make([]byte, 64*1024)
	for {
		// Reads may split an I/Q pair; the demodulator carries the odd byte.
		n, err := br.Read(buf)
		if n > 0 {
			sink(buf[:n])
		}
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if errors.Is(err, io.EOF) {
				return errors.New("rtl_tcp closed the connection")
			}
			return err
		}
	}
}
