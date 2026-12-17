// Copyright (c) 2021 <xael.south@yandex.com> (rtl-wmbus, BSD-2-Clause)
// Go port: Copyright 2026 Gunnar Inge. See NOTICE.

package demod

// T1/C1 packet decoder (rtl-wmbus t1_c1_packet_decoder.h): a bit-serial
// state machine fed one demodulated bit at a time.

const (
	captureThreshold = 5 // PACKET_CAPTURE_THRESHOLD: drop a packet when RSSI falls below

	c1ModeA      = 0b010101001100
	c1ModeB      = 0b010101000011
	c1ModeTrailr = 0b1101

	bitData     = 1 << 0
	bitPreamble = 1 << 1
)

var highNibble3of6 = [64]uint8{
	0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0x30, 0xFF, 0x10, 0x20, 0xFF,
	0xFF, 0xFF, 0xFF, 0x70, 0xFF, 0xFF, 0x00, 0xFF, 0xFF, 0x50, 0x60, 0xFF, 0x40, 0xFF, 0xFF, 0xFF,
	0xFF, 0xFF, 0xFF, 0xB0, 0xFF, 0x90, 0xA0, 0xFF, 0xFF, 0xF0, 0xFF, 0xFF, 0x80, 0xFF, 0xFF, 0xFF,
	0xFF, 0xD0, 0xE0, 0xFF, 0xC0, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF,
}

var lowNibble3of6 = [64]uint8{
	0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0x03, 0xFF, 0x01, 0x02, 0xFF,
	0xFF, 0xFF, 0xFF, 0x07, 0xFF, 0xFF, 0x00, 0xFF, 0xFF, 0x05, 0x06, 0xFF, 0x04, 0xFF, 0xFF, 0xFF,
	0xFF, 0xFF, 0xFF, 0x0B, 0xFF, 0x09, 0x0A, 0xFF, 0xFF, 0x0F, 0xFF, 0xFF, 0x08, 0xFF, 0xFF, 0xFF,
	0xFF, 0x0D, 0x0E, 0xFF, 0x0C, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF, 0xFF,
}

// fullLenA is the on-air length (L byte, data and block CRCs) of a frame
// format A telegram for an L field.
func fullLenA(l int) int {
	if l < 10 {
		return l + 3
	}
	return 1 + l + ((l-10+15)/16+1)*2
}

// States, numbered as in the C table.
const (
	stIdle            = 0
	stT1LHighFirst    = 1
	stT1LHighLast     = 6
	stT1LLowFirst     = 7
	stT1LLowLast      = 12
	stT1DHighFirst    = 13
	stT1DHighLast     = 18
	stT1DLowFirst     = 19
	stT1DLowLast      = 24
	stT1Done          = 25
	stC1ModeFirst     = 26
	stC1ModeLast      = 29
	stC1LFirst        = 30
	stC1LLast         = 37
	stC1DFirst        = 38
	stC1DLast         = 45
	stC1Done          = 46
	maxPacketWithCRCs = 290
)

type packetDecoder struct {
	algo        string
	state       int
	currentRSSI uint32
	packetRSSI  uint32
	err3of6     bool
	c1          bool
	frameB      bool
	l, L        int
	mode        uint32
	byt         uint32
	packet      [maxPacketWithCRCs]byte
	emit        func(Frame)
}

func (d *packetDecoder) reset() {
	emit, algo := d.emit, d.algo
	*d = packetDecoder{emit: emit, algo: algo}
}

func (d *packetDecoder) firstBit(bit uint32) { d.byt = bit & bitData }
func (d *packetDecoder) nextBit(bit uint32)  { d.byt = d.byt<<1 | bit&bitData }

func (d *packetDecoder) run(st int, bit uint32) {
	switch {
	case st == stIdle:
		if bit&bitPreamble == 0 {
			d.reset()
		}
	case st == stT1Done || st == stC1Done:
	case st == stT1LHighFirst:
		d.firstBit(bit)
		d.packetRSSI = d.currentRSSI
	case st == stT1LHighLast:
		d.nextBit(bit)
		d.mode = d.byt
		d.L = int(highNibble3of6[d.byt])
		d.err3of6, d.c1, d.frameB = false, false, false
	case st == stT1LLowFirst, st == stT1DHighFirst, st == stT1DLowFirst,
		st == stC1ModeFirst, st == stC1LFirst, st == stC1DFirst:
		d.firstBit(bit)
	case st == stT1LLowLast:
		d.nextBit(bit)
		d.mode = d.mode<<6 | d.byt
		b := lowNibble3of6[d.byt]
		if d.L == 0xFF || b == 0xFF {
			switch d.mode {
			case c1ModeA:
				d.frameB = false
				d.state = stC1ModeFirst
			case c1ModeB:
				d.frameB = true
				d.state = stC1ModeFirst
			default:
				d.reset()
			}
			return
		}
		d.frameB, d.c1 = false, false
		d.L |= int(b)
		d.l = 0
		d.packet[d.l] = byte(d.L)
		d.l++
		d.L = fullLenA(d.L)
	case st == stT1DHighLast:
		d.nextBit(bit)
		b := highNibble3of6[d.byt]
		if b == 0xFF {
			d.err3of6 = true
		}
		d.packet[d.l] = b
	case st == stT1DLowLast:
		d.nextBit(bit)
		b := lowNibble3of6[d.byt]
		if b == 0xFF {
			d.err3of6 = true
		}
		d.packet[d.l] |= b
		d.l++
		if d.l < d.L {
			d.state = stT1DHighFirst
		}
	case st == stC1ModeLast:
		d.nextBit(bit)
		d.mode = d.mode<<4 | d.byt
		if d.byt == c1ModeTrailr {
			d.c1 = true
		} else {
			d.reset()
		}
	case st == stC1LLast:
		d.nextBit(bit)
		d.L = int(d.byt)
		d.l = 0
		d.packet[d.l] = byte(d.L)
		d.l++
		if d.frameB {
			d.L = 1 + d.L
		} else {
			d.L = fullLenA(d.L)
		}
	case st == stC1DLast:
		d.nextBit(bit)
		d.packet[d.l] = byte(d.byt)
		d.l++
		if d.l < d.L {
			d.state = stC1DFirst
		}
	default: // a middle bit of a symbol
		d.nextBit(bit)
	}
}

// feed is t1_c1_packet_decoder: the state pointer is advanced before the
// state function runs, which may then jump or reset.
func (d *packetDecoder) feed(bit, rssi uint32) {
	d.currentRSSI = rssi
	st := d.state
	d.state++
	d.run(st, bit)
	if d.l > d.L || d.L > maxPacketWithCRCs {
		d.reset()
		return
	}
	switch d.state {
	case stIdle:
	case stT1Done, stC1Done:
		raw := d.packet[:d.L]
		var ok bool
		var data []byte
		if d.frameB {
			ok = checkCRCB(raw)
			data = cookB(raw)
		} else {
			ok = checkCRCA(raw)
			data = cookA(raw)
		}
		mode := "T1"
		if d.c1 {
			mode = "C1"
		}
		if d.emit != nil {
			d.emit(Frame{
				Mode: mode, FrameB: d.frameB, CRCOK: ok, CodingOK: !d.err3of6,
				RSSI: d.packetRSSI, EndRSSI: rssi, Data: data, Algorithm: d.algo,
			})
		}
		d.reset()
	default:
		if rssi < captureThreshold {
			d.reset()
		}
	}
}

// Frame is one received telegram.
type Frame struct {
	Mode      string // "T1" or "C1"
	FrameB    bool   // C1 frame format B
	CRCOK     bool   // every block CRC matched
	CodingOK  bool   // T1: no invalid 3-of-6 symbol
	RSSI      uint32 // amplitude at the start (rtl-wmbus scale, not dBm)
	EndRSSI   uint32
	Data      []byte // L field onwards with the block CRCs removed (L as for format A)
	Algorithm string // "rla" (run length) or "t2a" (time-2 clock recovery)
}

// crc is the EN 13757-4 CRC (polynomial 0x3D65, inverted).
func crc(b []byte) uint16 {
	var c uint16
	for _, x := range b {
		c ^= uint16(x) << 8
		for range 8 {
			if c&0x8000 != 0 {
				c = c<<1 ^ 0x3D65
			} else {
				c <<= 1
			}
		}
	}
	return ^c
}

func blockOK(b []byte) bool {
	n := len(b)
	return n >= 2 && crc(b[:n-2]) == uint16(b[n-2])<<8|uint16(b[n-1])
}

func checkCRCA(p []byte) bool {
	if len(p) < 12 || !blockOK(p[:12]) {
		return false
	}
	for p = p[12:]; len(p) > 0; {
		n := min(len(p), 18)
		if !blockOK(p[:n]) {
			return false
		}
		p = p[n:]
	}
	return true
}

func checkCRCB(p []byte) bool {
	if len(p) < 12 {
		return false
	}
	for len(p) > 0 {
		n := min(len(p), 128)
		if !blockOK(p[:n]) {
			return false
		}
		p = p[n:]
	}
	return true
}

func cookA(p []byte) []byte {
	if len(p) < 12 || p[0] == 0 {
		return nil
	}
	out := append([]byte(nil), p[:10]...)
	for p = p[12:]; len(p) > 0; {
		n := min(len(p), 18)
		if n < 2 {
			break
		}
		out = append(out, p[:n-2]...)
		p = p[n:]
	}
	return out
}

// cookB strips format B CRCs and rewrites L to exclude them, as rtl-wmbus does.
func cookB(p []byte) []byte {
	if len(p) < 12 || p[0] < 2 {
		return nil
	}
	var out []byte
	l := p[0]
	for len(p) > 0 {
		n := min(len(p), 128)
		if n < 2 {
			break
		}
		out = append(out, p[:n-2]...)
		p = p[n:]
		l -= 2
	}
	out[0] = l
	return out
}
