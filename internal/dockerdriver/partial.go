package dockerdriver

// partials joins the pieces Docker cuts long lines into (16KB each). Pieces of one line come
// in order on one stream, so one buffer per stream is enough.
type partials struct {
	maxSize int
	streams map[string]*partialBuf
}

type partialBuf struct {
	buf       []byte
	first     int64
	truncated bool
	active    bool
}

func newPartials(maxSize int) *partials {
	return &partials{maxSize: maxSize, streams: map[string]*partialBuf{}}
}

// add takes an entry and returns a complete line when there is one. The returned slice is
// valid until the next call.
func (p *partials) add(e *logEntry) (line []byte, t int64, truncated, ok bool) {
	// Docker ≥ 18.06 sets metadata on every piece and Last on the final one; older versions
	// set Partial on every piece but the last.
	more := e.Partial && (!e.HasMeta || !e.Last)
	pb := p.streams[e.Source]

	if pb == nil || !pb.active {
		if !more {
			if len(e.Line) > p.maxSize {
				return e.Line[:p.maxSize], e.TimeNano, true, true
			}
			return e.Line, e.TimeNano, false, true
		}
		if pb == nil {
			pb = &partialBuf{}
			p.streams[e.Source] = pb
		}
		pb.buf, pb.first, pb.truncated, pb.active = pb.buf[:0], e.TimeNano, false, true
	}

	if room := p.maxSize - len(pb.buf); room < len(e.Line) {
		pb.buf = append(pb.buf, e.Line[:max(room, 0)]...)
		pb.truncated = true
	} else {
		pb.buf = append(pb.buf, e.Line...)
	}
	if more {
		return nil, 0, false, false
	}
	pb.active = false
	line, t, truncated = pb.buf, pb.first, pb.truncated
	if cap(pb.buf) > 256<<10 { // let a huge buffer go after use
		pb.buf = nil
	}
	return line, t, truncated, true
}

// flush returns the unfinished lines, for the end of the stream.
func (p *partials) flush(fn func(line []byte, stream string, t int64, truncated bool)) {
	for stream, pb := range p.streams {
		if pb.active && len(pb.buf) > 0 {
			fn(pb.buf, stream, pb.first, pb.truncated)
		}
		pb.active = false
	}
}
