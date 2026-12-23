package main

import (
	"bytes"
	"io"
	"regexp"
	"strconv"
	"sync"
)

// A stage advance or increased work counter extends the stall deadline. Repeated
// log lines and the startup-log heartbeat do not. Wave 1 can emit
// AC2_PROGRESS <stage> <completed-units> for migration checkpoints.
type readinessProgress struct {
	mu     sync.Mutex
	seq    uint64
	counts map[string]uint64
}

func newReadinessProgress() *readinessProgress {
	return &readinessProgress{counts: make(map[string]uint64)}
}

func (p *readinessProgress) sequence() uint64 {
	p.mu.Lock()
	defer p.mu.Unlock()
	return p.seq
}

func (p *readinessProgress) advance(stage string, count uint64) {
	p.mu.Lock()
	defer p.mu.Unlock()
	if count > p.counts[stage] {
		p.counts[stage] = count
		p.seq++
	}
}

var stageLine = regexp.MustCompile(`\[([1-5])/5\]`)
var downloadLine = regexp.MustCompile(`\[1/5\][^0-9]*([0-9]+(?:\.[0-9]+)?)\s*(?:MB|MiB)`)
var workLine = regexp.MustCompile(`(?:^| )AC2_PROGRESS ([A-Za-z0-9_-]+) ([0-9]+)\s*$`)

func (p *readinessProgress) record(line []byte) {
	if m := workLine.FindSubmatch(line); m != nil {
		n, _ := strconv.ParseUint(string(m[2]), 10, 64)
		p.advance(string(m[1]), n)
	} else if m := downloadLine.FindSubmatch(line); m != nil {
		n, _ := strconv.ParseFloat(string(m[1]), 64)
		p.advance("download", uint64(n*1000000))
	} else if m := stageLine.FindSubmatch(line); m != nil {
		p.advance("managed_stage", uint64(m[1][0]-'0'))
	}
}

type progressStream struct {
	progress *readinessProgress
	dst      io.Writer
	pending  []byte
}

func (p *readinessProgress) observe(dst io.Writer) io.Writer {
	return &progressStream{progress: p, dst: dst}
}

func (s *progressStream) Write(b []byte) (int, error) {
	n, err := s.dst.Write(b)
	s.pending = append(s.pending, b...)
	for {
		i := bytes.IndexByte(s.pending, '\n')
		if i < 0 {
			break
		}
		s.progress.record(s.pending[:i])
		s.pending = s.pending[i+1:]
	}
	return n, err
}
