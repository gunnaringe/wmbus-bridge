package source

import (
	"context"
	"io"
	"strings"
)

// Radio settings shared by the bridge and the relay.
type Radio struct {
	RTLSDRPath  string
	Device      string
	FrequencyHz uint32
	SampleRate  uint32
	GainDB      float64
	PPM         int
}

// ForSpec returns the dongle streamer for "rtl_sdr" or "rtl_tcp://HOST:PORT",
// or nil for anything else.
func (r Radio) ForSpec(spec string) Streamer {
	switch {
	case spec == "rtl_sdr":
		return &RTLSDR{Path: r.RTLSDRPath, Device: r.Device, FrequencyHz: r.FrequencyHz, SampleRate: r.SampleRate, GainDB: r.GainDB, PPM: r.PPM}
	case strings.HasPrefix(spec, "rtl_tcp://"):
		return &RTLTCP{Addr: strings.TrimPrefix(spec, "rtl_tcp://"), FrequencyHz: r.FrequencyHz, SampleRate: r.SampleRate, GainDB: r.GainDB, PPM: r.PPM}
	}
	return nil
}

// Copy reads a recording (file or stdin) into sink until EOF or ctx ends.
func Copy(ctx context.Context, rd io.Reader, sink func([]byte)) error {
	buf := make([]byte, 64*1024)
	for ctx.Err() == nil {
		n, err := rd.Read(buf)
		if n > 0 {
			sink(buf[:n])
		}
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}
