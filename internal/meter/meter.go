// Package meter decrypts and decodes telegrams from one Kamstrup water meter
// (flowIQ 2200, Multical 21 and friends) with github.com/cB-Sigma/mbus and
// turns them into readings.
package meter

import (
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/cB-Sigma/mbus/records"
	"github.com/cB-Sigma/mbus/wireless"
)

// Reading is one decoded telegram (field names follow wmbusmeters' flowiq2200 driver).
type Reading struct {
	Media                   string   `json:"media"`
	ID                      string   `json:"id"`
	Status                  string   `json:"status"`
	TotalM3                 *float64 `json:"total_m3,omitempty"`
	TargetM3                *float64 `json:"target_m3,omitempty"`
	TargetDate              string   `json:"target_date,omitempty"`
	FlowM3h                 *float64 `json:"flow_m3h,omitempty"`
	MaxFlowM3h              *float64 `json:"max_flow_m3h,omitempty"`
	MinFlowM3h              *float64 `json:"min_flow_m3h,omitempty"`
	MinFlowTemperatureC     *float64 `json:"min_flow_temperature_c,omitempty"`
	MaxFlowTemperatureC     *float64 `json:"max_flow_temperature_c,omitempty"`
	MinExternalTemperatureC *float64 `json:"min_external_temperature_c,omitempty"`
	Timestamp               string   `json:"timestamp"`
	RSSI                    uint32   `json:"rssi,omitempty"` // rtl-wmbus amplitude scale, not dBm
	Frame                   string   `json:"frame_type"`     // "full" or "compact"
}

// Config describes the meter.
type Config struct {
	ID        string // 8 digits, as printed: "12345678"
	Key       []byte // AES-128
	StateFile string // where compact-frame formats are kept across restarts ("" = memory only)
}

var (
	// ErrOtherMeter is returned for telegrams from other meters.
	ErrOtherMeter = errors.New("telegram from another meter")
	// ErrFormatUnknown means a compact frame arrived before any full frame with its format.
	ErrFormatUnknown = wireless.ErrFormatUnknown
)

// Decoder is safe for concurrent use.
type Decoder struct {
	cfg   Config
	mu    sync.Mutex
	cache *wireless.FormatCache
	key   string // cache key of our meter, set on first telegram
}

// New loads the format cache from cfg.StateFile if it exists.
func New(cfg Config) (*Decoder, error) {
	if len(cfg.Key) != 16 {
		return nil, errors.New("meter: key must be 16 bytes (32 hex digits)")
	}
	if len(cfg.ID) != 8 {
		return nil, errors.New("meter: id must be 8 digits")
	}
	d := &Decoder{cfg: cfg, cache: wireless.NewFormatCache(8)}
	if cfg.StateFile != "" {
		b, err := os.ReadFile(cfg.StateFile)
		switch {
		case err == nil:
			var saved []wireless.SavedFormat
			if err := json.Unmarshal(b, &saved); err != nil {
				return nil, fmt.Errorf("meter: state file %s: %w", cfg.StateFile, err)
			}
			d.cache.Restore(saved)
		case !errors.Is(err, os.ErrNotExist):
			return nil, err
		}
	}
	return d, nil
}

// KnownFormats returns how many compact-frame formats are cached.
func (d *Decoder) KnownFormats() int { return d.cache.Len() }

// Decode handles one frame (L field onwards, without block CRCs). It returns
// ErrOtherMeter for frames from other meters.
func (d *Decoder) Decode(frame []byte, now time.Time) (*Reading, error) {
	h, err := wireless.ParseHeader(frame)
	if err != nil {
		return nil, err
	}
	if h.ID != d.cfg.ID {
		return nil, ErrOtherMeter
	}
	tg, err := wireless.Decode(frame, wireless.FormatNoCRC, func(wireless.Header) []byte { return d.cfg.Key })
	if tg == nil {
		return nil, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	info, err := d.cache.Complete(tg, err)
	if err != nil {
		return nil, err
	}
	if info.Kind == wireless.KindFull {
		// The cache only learns formats of meters it has seen send compact
		// frames; ours does, so store every full frame's format right away.
		if f, ferr := wireless.BuildFormat(tg.APL); ferr == nil {
			d.cache.Put(tg.Meter.Key(), f)
		}
	}
	r := toReading(d.cfg, tg, now)
	r.Frame = info.Kind
	// The reading is good even if the formats cannot be saved; only a
	// restart would cost compact frames until the next full frame.
	if err := d.saveLocked(); err != nil {
		return r, &SaveError{Err: err}
	}
	return r, nil
}

// SaveError is returned together with a valid reading when the learned
// formats could not be written to the state file.
type SaveError struct{ Err error }

func (e *SaveError) Error() string { return "saving learned formats: " + e.Err.Error() }
func (e *SaveError) Unwrap() error { return e.Err }

func (d *Decoder) saveLocked() error {
	if d.cfg.StateFile == "" {
		return nil
	}
	saved, changed := d.cache.Snapshot()
	if !changed {
		return nil
	}
	b, err := json.Marshal(saved)
	if err != nil {
		return err
	}
	tmp := d.cfg.StateFile + ".tmp"
	if err := os.MkdirAll(filepath.Dir(d.cfg.StateFile), 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(tmp, b, 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, d.cfg.StateFile)
}

func toReading(cfg Config, tg *wireless.Telegram, now time.Time) *Reading {
	r := &Reading{
		Media:     strings.ReplaceAll(records.Medium(tg.Meter.DeviceType), "_", " "),
		ID:        cfg.ID,
		Status:    "OK",
		Timestamp: now.UTC().Format(time.RFC3339),
	}
	for _, rec := range tg.Records {
		if rec.Manufacturer && rec.VIF == 0xFF && len(rec.VIFE) > 0 && (rec.VIFE[0] == 0x20 || rec.VIFE[0] == 0x23) {
			r.Status = status(rec.Raw)
			continue
		}
		v := number(rec.Value)
		if rec.Invalid {
			v = nil
		}
		switch {
		case rec.Quantity == "volume" && rec.Storage == 0 && rec.Function == "instantaneous":
			r.TotalM3 = round(v, 3)
		case rec.Quantity == "volume" && rec.Storage == 1:
			r.TargetM3 = round(v, 3)
		case rec.Quantity == "date" && rec.Storage == 1:
			if s, ok := rec.Value.(string); ok {
				r.TargetDate = s
			}
		case rec.Quantity == "volume_flow" && rec.Storage == 0 && rec.Function == "instantaneous":
			r.FlowM3h = round(v, 3)
		case rec.Quantity == "volume_flow" && rec.Function == "maximum":
			r.MaxFlowM3h = round(v, 3)
		case rec.Quantity == "volume_flow" && rec.Function == "minimum":
			r.MinFlowM3h = round(v, 3)
		case rec.Quantity == "flow_temperature" && rec.Function == "minimum":
			r.MinFlowTemperatureC = round(v, 2)
		case rec.Quantity == "flow_temperature" && rec.Function == "maximum":
			r.MaxFlowTemperatureC = round(v, 2)
		case rec.Quantity == "external_temperature" && rec.Function == "minimum":
			r.MinExternalTemperatureC = round(v, 2)
		}
	}
	return r
}

func number(x any) *float64 {
	var f float64
	switch n := x.(type) {
	case float64:
		f = n
	case int64:
		f = float64(n)
	case uint64:
		f = float64(n)
	case int:
		f = float64(n)
	default:
		return nil
	}
	return &f
}

// status reads Kamstrup's info codes (first byte): dry, reverse, leak, burst.
func status(raw []byte) string {
	if len(raw) == 0 {
		return "OK"
	}
	var b [4]byte
	copy(b[:], raw)
	v := binary.LittleEndian.Uint32(b[:])
	var s []string
	for _, f := range []struct {
		bit  uint32
		name string
	}{{0x01, "DRY"}, {0x02, "REVERSE"}, {0x04, "LEAK"}, {0x08, "BURST"}} {
		if v&f.bit != 0 {
			s = append(s, f.name)
		}
	}
	if len(s) == 0 {
		return "OK"
	}
	return strings.Join(s, " ")
}

func round(v *float64, places int) *float64 {
	if v == nil {
		return nil
	}
	p := math.Pow(10, float64(places))
	x := math.Round(*v*p) / p
	return &x
}

// ParseKey reads a 32-hex-digit key, ignoring whitespace and a "key=" or
// "aes_key=" prefix, so a file holding just the key or a key=value line works.
func ParseKey(s string) ([]byte, error) {
	for _, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		if i := strings.IndexByte(line, '='); i >= 0 {
			k := strings.TrimSpace(line[:i])
			if k != "key" && k != "aes_key" {
				continue
			}
			line = strings.TrimSpace(line[i+1:])
		}
		b, err := hex.DecodeString(line)
		if err != nil || len(b) != 16 {
			return nil, errors.New("meter: key is not 32 hex digits")
		}
		return b, nil
	}
	return nil, errors.New("meter: no key found")
}
