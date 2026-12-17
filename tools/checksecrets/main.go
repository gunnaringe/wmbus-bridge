// Command checksecrets refuses commits that would publish an encryption key
// or a radio recording. It runs from prek (prek.toml) on the staged files and
// on the commit message, and in CI on the whole tree.
//
//	go run ./tools/checksecrets FILE...
//
// Rules:
//   - a 32-hex-digit string (the shape of an AES-128 key), or 16 bytes
//     spelled out as a hex list ("0x28, 0xF6, ..." or "28 F6 ..."), unless
//     it is in tools/checksecrets/public-keys.txt;
//   - any key from the key files listed in .secret-key-files (gitignored, one
//     path per line, for the machine that holds real keys), found in any
//     formatting: case and every non-hex character are ignored;
//   - radio recordings (*.cu8, *.cs8, *.iq, *.bin, *.raw, *.sigmf-data),
//     except the public sample in internal/demod/testdata.
package main

import (
	"bufio"
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	// Words of letters and digits; one that is 32 hex digits, optionally
	// after 0x, has the shape of an AES-128 key.
	word    = regexp.MustCompile(`[0-9A-Za-z]+`)
	hexWord = regexp.MustCompile(`^(?:0[xX])?([0-9A-Fa-f]{32})$`)
	// One byte: "0x28", "28" as a word, or the escape "\x28".
	byteToken = regexp.MustCompile(`(?i)\\x[0-9a-f]{2}|\b(?:0x)?[0-9a-f]{2}\b`)
	byteSep   = regexp.MustCompile(`^[\s,:]*$`)
	hexOnly   = regexp.MustCompile(`[^0-9a-f]`)

	recording         = regexp.MustCompile(`(?i)\.(cu8|cs8|cs16|iq|bin|raw|sigmf-data)$`)
	allowedRecordings = map[string]bool{"internal/demod/testdata/rtl-wmbus-samples2.cu8": true}
)

// byteRuns finds runs of exactly 16 hex bytes ("0x28, 0xF6, ..." or
// "28 F6 ..."), also across line breaks; longer runs (tables, frames) are not
// keys. It returns each run with its 1-based line number.
func byteRuns(text string) (runs []string, lines []int) {
	locs := byteToken.FindAllStringIndex(text, -1)
	for i := 0; i < len(locs); {
		j := i
		for j+1 < len(locs) && byteSep.MatchString(text[locs[j][1]:locs[j+1][0]]) {
			j++
		}
		if j-i+1 == 16 {
			runs = append(runs, text[locs[i][0]:locs[j][1]])
			lines = append(lines, 1+strings.Count(text[:locs[i][0]], "\n"))
		}
		i = j + 1
	}
	return
}

func normalize(s string) string { return hexOnly.ReplaceAllString(strings.ToLower(s), "") }

// readKeys reads 32-hex-digit keys from a file: whole lines, or key=/aes_key=
// values; comments after # are ignored.
func readKeys(path string) ([]string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var keys []string
	for _, line := range strings.Split(string(b), "\n") {
		line, _, _ = strings.Cut(line, "#")
		if _, v, ok := strings.Cut(line, "="); ok {
			line = v
		}
		if k := normalize(line); len(k) == 32 {
			keys = append(keys, k)
		}
	}
	return keys, nil
}

func repoRoot() string {
	dir, _ := os.Getwd()
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		if filepath.Dir(d) == d {
			return dir
		}
	}
}

type checker struct {
	public  map[string]bool
	secrets []string // real keys, normalized
}

func (c *checker) file(name string, data []byte) []string {
	var problems []string
	if recording.MatchString(name) && !allowedRecordings[filepath.ToSlash(name)] {
		problems = append(problems, "radio recording (may contain decryptable telegrams); keep it out of git")
	}
	if bytes.IndexByte(data, 0) >= 0 {
		return problems // binary: only the name rule applies
	}
	if len(c.secrets) > 0 {
		all := normalize(string(data))
		for _, k := range c.secrets {
			if strings.Contains(all, k) {
				problems = append(problems, "contains a real meter key (from .secret-key-files)")
				break
			}
		}
	}
	runs, at := byteRuns(string(data))
	for i, r := range runs {
		if !c.public[normalize(r)] {
			problems = append(problems, fmt.Sprintf("line %d: looks like an AES key written as 16 bytes (not shown); public test keys go in tools/checksecrets/public-keys.txt", at[i]))
		}
	}
	sc := bufio.NewScanner(bytes.NewReader(data))
	sc.Buffer(make([]byte, 1<<20), 1<<24)
	for n := 1; sc.Scan(); n++ {
		line := sc.Text()
		var found []string
		for _, w := range word.FindAllString(line, -1) {
			if m := hexWord.FindStringSubmatch(w); m != nil {
				found = append(found, m[1])
			}
		}
		for _, f := range found {
			if !c.public[normalize(f)] {
				// Never print the match: it may be the real key.
				problems = append(problems, fmt.Sprintf("line %d: looks like an AES key (32 hex digits, not shown); public test keys go in tools/checksecrets/public-keys.txt", n))
			}
		}
	}
	return problems
}

func main() {
	root := repoRoot()
	c := &checker{public: map[string]bool{}}
	pub, err := readKeys(filepath.Join(root, "tools/checksecrets/public-keys.txt"))
	if err != nil {
		fmt.Fprintln(os.Stderr, "checksecrets:", err)
		os.Exit(2)
	}
	for _, k := range pub {
		c.public[k] = true
	}
	if b, err := os.ReadFile(filepath.Join(root, ".secret-key-files")); err == nil {
		for _, p := range strings.Split(string(b), "\n") {
			p = strings.TrimSpace(p)
			if p == "" || strings.HasPrefix(p, "#") {
				continue
			}
			if strings.HasPrefix(p, "~/") {
				home, _ := os.UserHomeDir()
				p = filepath.Join(home, p[2:])
			}
			keys, err := readKeys(p)
			if err != nil {
				fmt.Fprintf(os.Stderr, "checksecrets: .secret-key-files: %v\n", err)
				os.Exit(2)
			}
			c.secrets = append(c.secrets, keys...)
		}
	}
	bad := false
	for _, name := range os.Args[1:] {
		data, err := os.ReadFile(name)
		if err != nil {
			if os.IsNotExist(err) {
				continue // deleted in this commit
			}
			fmt.Fprintln(os.Stderr, "checksecrets:", err)
			os.Exit(2)
		}
		for _, p := range c.file(name, data) {
			fmt.Printf("%s: %s\n", name, p)
			bad = true
		}
	}
	if bad {
		fmt.Println("\nRefused: this would publish a key or a recording. Remove it (and from the commit message).")
		os.Exit(1)
	}
}
