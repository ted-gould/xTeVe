package mpegts

import (
	"bytes"
	"io"
	"testing"
)

// FuzzParser writes an arbitrary stream into the parser in arbitrary chunks
// and checks that Next and NextInto agree, that every packet is a whole packet
// starting with the sync byte, and that chunking does not change the result.
func FuzzParser(f *testing.F) {
	packet := make([]byte, PacketSize)
	packet[0] = SyncByte
	f.Add(bytes.Repeat(packet, 3), byte(50))
	f.Add(append([]byte("junk"), bytes.Repeat(packet, 2)...), byte(1))
	f.Add(bytes.Repeat([]byte{SyncByte}, 400), byte(187))
	f.Add([]byte{}, byte(0))

	f.Fuzz(func(t *testing.T, data []byte, chunk byte) {
		whole := parseAll(data, len(data)+1, false)
		chunked := parseAll(data, int(chunk)+1, false)
		into := parseAll(data, int(chunk)+1, true)

		if !equalPackets(whole, chunked) || !equalPackets(whole, into) {
			t.Fatalf("results differ: whole=%d chunked=%d into=%d packets", len(whole), len(chunked), len(into))
		}
		if len(whole)*PacketSize > len(data) {
			t.Fatalf("%d packets from %d bytes", len(whole), len(data))
		}
		for i, p := range whole {
			if len(p) != PacketSize || p[0] != SyncByte {
				t.Fatalf("packet %d: len %d, first byte %#x", i, len(p), p[0])
			}
			if !bytes.Contains(data, p) {
				t.Fatalf("packet %d is not part of the input", i)
			}
		}
	})
}

// parseAll feeds data to a parser chunk bytes at a time and drains it after
// every write.
func parseAll(data []byte, chunk int, useInto bool) [][]byte {
	p := NewParser()
	var packets [][]byte
	for len(data) > 0 {
		n := min(chunk, len(data))
		_, _ = p.Write(data[:n])
		data = data[n:]
		for {
			var pkt []byte
			var err error
			if useInto {
				pkt = make([]byte, PacketSize)
				err = p.NextInto(pkt)
			} else {
				pkt, err = p.Next()
			}
			if err == io.EOF {
				break
			}
			if err != nil {
				panic(err)
			}
			packets = append(packets, pkt)
		}
	}
	return packets
}

func equalPackets(a, b [][]byte) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}

// FuzzExtractPCR checks that ExtractPCR never panics on short or arbitrary
// packets and that a PCR fits the 42-bit field it is read from.
func FuzzExtractPCR(f *testing.F) {
	pcr := make([]byte, PacketSize)
	pcr[0], pcr[3], pcr[4], pcr[5] = SyncByte, 0x30, 7, 0x10
	copy(pcr[6:12], []byte{0xff, 0xff, 0xff, 0xff, 0xff, 0xff})
	f.Add(pcr)
	f.Add([]byte{SyncByte, 0, 0, 0x30})
	f.Fuzz(func(t *testing.T, packet []byte) {
		v, ok := ExtractPCR(packet)
		if !ok {
			if v != 0 {
				t.Fatalf("no PCR but value %d", v)
			}
			return
		}
		const maxPCR = ((1<<33)-1)*300 + 511
		if v < 0 || v > maxPCR {
			t.Fatalf("PCR %d outside [0, %d]", v, maxPCR)
		}
	})
}
