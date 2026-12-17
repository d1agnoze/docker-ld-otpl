// Package dockerdriver adapts the Docker log driver plugin protocol to the core pipeline.
package dockerdriver

import (
	"bufio"
	"encoding/binary"
	"errors"
	"fmt"
	"io"

	"google.golang.org/protobuf/encoding/protowire"
)

// logEntry is Docker's logdriver.LogEntry, decoded by hand to avoid importing the daemon.
//
//	message LogEntry {
//	  string source = 1; int64 time_nano = 2; bytes line = 3; bool partial = 4;
//	  PartialLogEntryMetadata partial_log_metadata = 5;
//	}
//	message PartialLogEntryMetadata { bool last = 1; string id = 2; int32 ordinal = 3; }
type logEntry struct {
	Source   string
	TimeNano int64
	Line     []byte // points into the decoder's buffer: valid until the next decode
	Partial  bool
	HasMeta  bool
	Last     bool
	ID       string
	Ordinal  int32
}

// maxEntrySize guards against a corrupt stream. Docker splits lines at 16KB.
const maxEntrySize = 4 << 20

type entryDecoder struct {
	r   *bufio.Reader
	buf []byte
}

func newEntryDecoder(r io.Reader) *entryDecoder {
	return &entryDecoder{r: bufio.NewReaderSize(r, 64<<10)}
}

// next reads one length-prefixed entry. It returns io.EOF at a clean end of stream.
func (d *entryDecoder) next(e *logEntry) error {
	var hdr [4]byte
	if _, err := io.ReadFull(d.r, hdr[:]); err != nil {
		if errors.Is(err, io.ErrUnexpectedEOF) {
			return io.EOF
		}
		return err
	}
	n := int(binary.BigEndian.Uint32(hdr[:]))
	if n > maxEntrySize {
		return fmt.Errorf("log entry of %d bytes: stream corrupt", n)
	}
	if cap(d.buf) < n {
		d.buf = make([]byte, n)
	}
	d.buf = d.buf[:n]
	if _, err := io.ReadFull(d.r, d.buf); err != nil {
		return err
	}
	return decodeEntry(d.buf, e)
}

func decodeEntry(b []byte, e *logEntry) error {
	*e = logEntry{}
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			e.Source, n = source(v), m
		case num == 2 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			e.TimeNano, n = int64(v), m
		case num == 3 && typ == protowire.BytesType:
			e.Line, n = protowire.ConsumeBytes(b)
		case num == 4 && typ == protowire.VarintType:
			v, m := protowire.ConsumeVarint(b)
			e.Partial, n = v != 0, m
		case num == 5 && typ == protowire.BytesType:
			var v []byte
			v, n = protowire.ConsumeBytes(b)
			if n >= 0 {
				e.HasMeta = true
				if err := decodeMeta(v, e); err != nil {
					return err
				}
			}
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
	}
	return nil
}

func decodeMeta(b []byte, e *logEntry) error {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
		switch {
		case num == 1 && typ == protowire.VarintType:
			var v uint64
			v, n = protowire.ConsumeVarint(b)
			e.Last = v != 0
		case num == 2 && typ == protowire.BytesType:
			var v []byte
			v, n = protowire.ConsumeBytes(b)
			e.ID = string(v)
		case num == 3 && typ == protowire.VarintType:
			var v uint64
			v, n = protowire.ConsumeVarint(b)
			e.Ordinal = int32(v)
		default:
			n = protowire.ConsumeFieldValue(num, typ, b)
		}
		if n < 0 {
			return protowire.ParseError(n)
		}
		b = b[n:]
	}
	return nil
}

// source avoids allocating the two common stream names.
func source(v []byte) string {
	switch string(v) {
	case "stdout":
		return "stdout"
	case "stderr":
		return "stderr"
	}
	return string(v)
}

// appendEntry encodes an entry with its length prefix, as Docker writes it. Used by tests and
// the benchmark tools.
func appendEntry(dst []byte, e *logEntry) []byte {
	var b []byte
	b = protowire.AppendTag(b, 1, protowire.BytesType)
	b = protowire.AppendString(b, e.Source)
	b = protowire.AppendTag(b, 2, protowire.VarintType)
	b = protowire.AppendVarint(b, uint64(e.TimeNano))
	b = protowire.AppendTag(b, 3, protowire.BytesType)
	b = protowire.AppendBytes(b, e.Line)
	if e.Partial {
		b = protowire.AppendTag(b, 4, protowire.VarintType)
		b = protowire.AppendVarint(b, 1)
	}
	if e.HasMeta {
		var m []byte
		if e.Last {
			m = protowire.AppendTag(m, 1, protowire.VarintType)
			m = protowire.AppendVarint(m, 1)
		}
		m = protowire.AppendTag(m, 2, protowire.BytesType)
		m = protowire.AppendString(m, e.ID)
		m = protowire.AppendTag(m, 3, protowire.VarintType)
		m = protowire.AppendVarint(m, uint64(e.Ordinal))
		b = protowire.AppendTag(b, 5, protowire.BytesType)
		b = protowire.AppendBytes(b, m)
	}
	dst = binary.BigEndian.AppendUint32(dst, uint32(len(b)))
	return append(dst, b...)
}

// AppendEntry is the exported form of appendEntry for tools outside the package.
func AppendEntry(dst []byte, source string, timeNano int64, line []byte) []byte {
	return appendEntry(dst, &logEntry{Source: source, TimeNano: timeNano, Line: line})
}
