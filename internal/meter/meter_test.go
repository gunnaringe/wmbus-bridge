package meter

import (
	"crypto/aes"
	"crypto/cipher"
	"encoding/hex"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// Test vectors are published wmbusmeters examples (simulations/simulation_c1.txt
// and simulations/serial_aes.msg) with their published test keys. Plaintext
// vectors are encrypted here with a made-up key using Kamstrup's ELL scheme.
var (
	publicKey = mustHex("28F64A24988064A079AA2C807D6102AE")
	testKey   = mustHex("000102030405060708090A0B0C0D0E0F")
	now       = time.Date(2026, 12, 17, 12, 0, 0, 0, time.UTC)
)

const (
	mc21Full    = "2A442D2C998734761B168D2091D37CAC21576C78_02FF207100041308190000441308190000615B7F616713"
	mc21Compact = "23442D2C998734761B168D2087D19EAD217F1779EDA86AB6_710008190000081900007F13"
	flowIQFull  = "4D44372C525252523A168D203894DF7920F93278_04FF23000000000413AEAC0000441364A80000426C812A023B000092013BEF01A2013B000006FF1B067000097000A1015B0C91015B14A1016713"
	// Encrypted on air, from serial_aes.msg.
	mc21Encrypted = "2A442D2C998734761B168D2091D37CAC21E1D68CDAFFCD3DC452BD802913FF7B1706CA9E355D6C2701CC24"
)

func mustHex(s string) []byte {
	b, err := hex.DecodeString(s)
	if err != nil {
		panic(err)
	}
	return b
}

// seal encrypts a plaintext vector the way a Kamstrup meter does: AES-CTR
// from the payload CRC on, IV = M(2) A(6) CC SN(4) FN(2) BC(1), FN = BC = 0.
func seal(v string, key []byte) []byte {
	b := mustHex(strings.ReplaceAll(v, "_", ""))
	iv := make([]byte, 16)
	copy(iv[0:8], b[2:10])
	iv[8] = b[11]
	copy(iv[9:13], b[13:17])
	blk, _ := aes.NewCipher(key)
	cipher.NewCTR(blk, iv).XORKeyStream(b[17:], b[17:])
	return b
}

func f(t *testing.T, name string, got *float64, want float64) {
	t.Helper()
	if got == nil || *got != want {
		t.Errorf("%s = %v, want %v", name, got, want)
	}
}

func TestEncryptedMulticalFromAir(t *testing.T) {
	d, _ := New(Config{ID: "76348799", Key: publicKey})
	r, err := d.Decode(mustHex(mc21Encrypted), now)
	if err != nil {
		t.Fatal(err)
	}
	f(t, "total_m3", r.TotalM3, 6.408)
	f(t, "target_m3", r.TargetM3, 6.408)
	if r.Status != "DRY" {
		t.Errorf("status = %q, want DRY", r.Status)
	}
}

func TestWrongKey(t *testing.T) {
	d, _ := New(Config{ID: "76348799", Key: testKey})
	if _, err := d.Decode(mustHex(mc21Encrypted), now); err == nil {
		t.Fatal("decoded with a wrong key")
	}
}

func TestFlowIQ2200(t *testing.T) {
	d, _ := New(Config{ID: "52525252", Key: testKey})
	r, err := d.Decode(seal(flowIQFull, testKey), now)
	if err != nil {
		t.Fatal(err)
	}
	// Expected values: wmbusmeters' published output for this telegram.
	f(t, "total_m3", r.TotalM3, 44.206)
	f(t, "target_m3", r.TargetM3, 43.108)
	f(t, "flow_m3h", r.FlowM3h, 0)
	f(t, "max_flow_m3h", r.MaxFlowM3h, 0.495)
	f(t, "min_flow_m3h", r.MinFlowM3h, 0)
	f(t, "min_flow_temperature_c", r.MinFlowTemperatureC, 12)
	f(t, "max_flow_temperature_c", r.MaxFlowTemperatureC, 20)
	f(t, "min_external_temperature_c", r.MinExternalTemperatureC, 19)
	if r.TargetDate != "2020-10-01" || r.Status != "OK" || r.Media != "cold water" {
		t.Errorf("date %q status %q media %q", r.TargetDate, r.Status, r.Media)
	}
}

func TestCompactNeedsFullFrameAndSurvivesRestart(t *testing.T) {
	state := filepath.Join(t.TempDir(), "formats.json")
	cfg := Config{ID: "76348799", Key: testKey, StateFile: state}
	d, _ := New(cfg)
	if _, err := d.Decode(seal(mc21Compact, testKey), now); !errors.Is(err, ErrFormatUnknown) {
		t.Fatalf("compact before full: err = %v, want ErrFormatUnknown", err)
	}
	if _, err := d.Decode(seal(mc21Full, testKey), now); err != nil {
		t.Fatal(err)
	}
	// A restart: a new decoder reads the format from disk.
	d2, err := New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	r, err := d2.Decode(seal(mc21Compact, testKey), now)
	if err != nil {
		t.Fatal(err)
	}
	f(t, "total_m3", r.TotalM3, 6.408)
	if r.Frame != "compact" {
		t.Errorf("frame = %q", r.Frame)
	}
}

func TestOtherMeter(t *testing.T) {
	d, _ := New(Config{ID: "12345678", Key: testKey})
	if _, err := d.Decode(mustHex(mc21Encrypted), now); !errors.Is(err, ErrOtherMeter) {
		t.Fatalf("err = %v", err)
	}
}

func TestParseKey(t *testing.T) {
	for _, s := range []string{
		"000102030405060708090a0b0c0d0e0f\n",
		"# comment\nmeter_id=1\naes_key=000102030405060708090A0B0C0D0E0F\n",
		"key=000102030405060708090A0B0C0D0E0F",
	} {
		k, err := ParseKey(s)
		if err != nil || hex.EncodeToString(k) != "000102030405060708090a0b0c0d0e0f" {
			t.Errorf("ParseKey(%q) = %x, %v", s, k, err)
		}
	}
}

func TestReadingSurvivesUnwritableState(t *testing.T) {
	d, err := New(Config{ID: "52525252", Key: testKey, StateFile: "/proc/no-such-dir/formats.json"})
	if err != nil {
		t.Fatal(err)
	}
	r, err := d.Decode(seal(flowIQFull, testKey), now)
	var se *SaveError
	if !errors.As(err, &se) {
		t.Fatalf("err = %v, want a SaveError", err)
	}
	if r == nil || r.TotalM3 == nil {
		t.Fatalf("reading lost: %+v", r)
	}
}
