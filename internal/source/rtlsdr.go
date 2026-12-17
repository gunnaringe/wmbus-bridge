package source

import (
	"bufio"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"
)

// RTLSDR runs the rtl_sdr command and reads samples from its stdout.
type RTLSDR struct {
	Path        string  // rtl_sdr binary; default "rtl_sdr"
	Device      string  // index or serial number (rtl_sdr -d); default "0"
	FrequencyHz uint32  // -f
	SampleRate  uint32  // -s
	GainDB      float64 // -g; <= 0 means automatic gain
	PPM         int     // -p
}

func (r *RTLSDR) Name() string { return "rtl_sdr" }

func (r *RTLSDR) args() []string {
	dev := r.Device
	if dev == "" {
		dev = "0"
	}
	a := []string{"-d", dev, "-f", strconv.FormatUint(uint64(r.FrequencyHz), 10), "-s", strconv.FormatUint(uint64(r.SampleRate), 10)}
	if r.GainDB > 0 {
		a = append(a, "-g", strconv.FormatFloat(r.GainDB, 'f', 1, 64))
	}
	if r.PPM != 0 {
		a = append(a, "-p", strconv.Itoa(r.PPM))
	}
	return append(a, "-")
}

var tunerLine = regexp.MustCompile(`^Found (.+) tuner`)

func (r *RTLSDR) Stream(ctx context.Context, sink func([]byte), info func(k, v string)) error {
	path := r.Path
	if path == "" {
		path = "rtl_sdr"
	}
	cmd := exec.CommandContext(ctx, path, r.args()...)
	// On cancel, ask politely first so librtlsdr releases the USB device;
	// kill it if it does not exit.
	cmd.Cancel = func() error { return cmd.Process.Signal(syscall.SIGTERM) }
	cmd.WaitDelay = 5 * time.Second
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start %s: %w", path, err)
	}

	// Keep the last stderr lines: they explain why rtl_sdr gave up
	// ("No supported devices found", "usb_claim_interface error -6", ...).
	var tail lastLines
	var wg sync.WaitGroup
	wg.Go(func() {
		sc := bufio.NewScanner(stderr)
		for sc.Scan() {
			line := strings.TrimSpace(sc.Text())
			if line == "" {
				continue
			}
			tail.add(line)
			if m := tunerLine.FindStringSubmatch(line); m != nil {
				info("tuner", m[1])
			}
		}
	})

	buf := make([]byte, 64*1024)
	var readErr error
	for {
		n, err := stdout.Read(buf)
		if n > 0 {
			sink(buf[:n])
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				readErr = err
			}
			break
		}
	}
	wg.Wait()
	waitErr := cmd.Wait()
	if ctx.Err() != nil {
		return context.Cause(ctx)
	}
	msg := "rtl_sdr exited"
	if waitErr != nil {
		msg = "rtl_sdr: " + waitErr.Error()
	} else if readErr != nil {
		msg = "rtl_sdr read: " + readErr.Error()
	}
	if t := tail.String(); t != "" {
		msg += " (" + t + ")"
	}
	return errors.New(msg)
}

type lastLines struct {
	mu    sync.Mutex
	lines []string
}

func (l *lastLines) add(s string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.lines = append(l.lines, s)
	if len(l.lines) > 3 {
		l.lines = l.lines[1:]
	}
}

func (l *lastLines) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return strings.Join(l.lines, "; ")
}
