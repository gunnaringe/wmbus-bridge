package relay

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"time"

	"github.com/gunnaringe/wmbus-bridge/internal/burst"
)

// Client reads a relay; it is a source.Streamer. Bursts go to the sink, each
// followed by burst.Gap; a status message calls OnStatus and an empty sink
// write, which keeps the supervisor's stall check satisfied between bursts.
type Client struct {
	Addr     string
	OnStatus func(Status)
}

func (c *Client) Name() string { return "relay " + c.Addr }

func (c *Client) Stream(ctx context.Context, sink func([]byte), info func(k, v string)) error {
	d := net.Dialer{Timeout: 10 * time.Second, KeepAlive: 15 * time.Second}
	conn, err := d.DialContext(ctx, "tcp", c.Addr)
	if err != nil {
		return err
	}
	defer conn.Close()
	stop := context.AfterFunc(ctx, func() { conn.Close() })
	defer stop()

	r := bufio.NewReaderSize(conn, 256*1024)
	conn.SetReadDeadline(time.Now().Add(10 * time.Second))
	if err := readHello(r); err != nil {
		return err
	}
	tuner := ""
	var buf []byte
	for {
		// The relay sends status every 10 s even when nothing is heard.
		conn.SetReadDeadline(time.Now().Add(35 * time.Second))
		typ, p, err := readMsg(r, buf)
		if err != nil {
			if ctx.Err() != nil {
				return context.Cause(ctx)
			}
			if errors.Is(err, io.EOF) {
				return errors.New("relay closed the connection")
			}
			return err
		}
		buf = p
		switch typ {
		case typeBurst:
			sink(p)
			sink(burst.Gap)
		case typeStatus:
			var st Status
			if err := json.Unmarshal(p, &st); err != nil {
				return fmt.Errorf("relay status: %w", err)
			}
			if st.Tuner != "" && st.Tuner != tuner {
				tuner = st.Tuner
				info("tuner", tuner)
			}
			if c.OnStatus != nil {
				c.OnStatus(st)
			}
			sink(nil)
		}
	}
}
