package main

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Keys are made at run time, so this file itself passes the check.
func newKey(t *testing.T) string {
	t.Helper()
	b := make([]byte, 16)
	rand.Read(b)
	return strings.ToUpper(hex.EncodeToString(b))
}

func spellBytes(k, sep string) string {
	var parts []string
	for i := 0; i < len(k); i += 2 {
		parts = append(parts, "0x"+k[i:i+2])
	}
	return strings.Join(parts, sep)
}

func TestRules(t *testing.T) {
	pub := "000102030405060708090A0B0C0D0E0F"
	real := newKey(t)
	c := &checker{public: map[string]bool{normalize(pub): true}, secrets: []string{normalize(real)}}
	other := newKey(t)
	cases := []struct {
		name, file, content string
		refused             bool
	}{
		{"public key", "a_test.go", `key := "` + pub + `"`, false},
		{"unknown key", "a.go", `key := "` + other + `"`, true},
		{"unknown key in a key= line", "notes.md", "aes_key=" + strings.ToLower(other), true},
		{"unknown key as Go bytes", "a.go", "k := []byte{" + spellBytes(other, ", ") + "}", true},
		{"unknown key spaced", "notes.md", "key: " + strings.ReplaceAll(spellBytes(other, " "), "0x", ""), true},
		{"long byte list is a frame, not a key", "a.go", "f := []byte{" + spellBytes(other+"0102030405", ", ") + "}", false},
		{"table wrapped at 16 per line", "a.go", "t := []byte{\n\t" + spellBytes(other, ", ") + ",\n\t" + spellBytes(other, ", ") + ",\n}", false},
		{"key on its own line in a table", "a.go", "k := []byte{\n\t" + spellBytes(other, ", ") + ",\n}", true},
		{"0x-prefixed key", "a.go", `k := "0x` + strings.ToLower(other) + `"`, true},
		{"key as \\x escapes", "a.go", `k := []byte("` + strings.ReplaceAll(spellBytes(other, ""), "0x", `\x`) + `")`, true},
		{"second key right after the first", "a.md", pub + " " + other, true},
		{"telegram hex string", "a.go", `"` + other + other + `"`, false},
		{"git sha", "a.md", "commit d4fde9d8288069db257ea3e7ae451d77c3daf99e", false},
		{"real key split up", "a.md", "the key is " + real[:8] + "-" + real[8:20] + " " + strings.ToLower(real[20:]), true},
		{"real key in a commit message", ".git/COMMIT_EDITMSG", "Fix\n\nkey " + real, true},
		{"recording", "dump.cu8", "", true},
		{"recording in testdata", "internal/demod/testdata/rtl-wmbus-samples2.cu8", "", false},
		{"binary is not scanned for tokens", "x.png", "\x00" + other, false},
	}
	for _, tc := range cases {
		got := len(c.file(tc.file, []byte(tc.content))) > 0
		if got != tc.refused {
			t.Errorf("%s: refused = %v, want %v", tc.name, got, tc.refused)
		}
	}
}

func TestReadKeys(t *testing.T) {
	k := newKey(t)
	p := filepath.Join(t.TempDir(), "key.txt")
	os.WriteFile(p, []byte("# a comment\nmeter_id=12345678\naes_key="+k+"\n"), 0o600)
	keys, err := readKeys(p)
	if err != nil || len(keys) != 1 || keys[0] != strings.ToLower(k) {
		t.Errorf("readKeys = %v, %v", keys, err)
	}
}
