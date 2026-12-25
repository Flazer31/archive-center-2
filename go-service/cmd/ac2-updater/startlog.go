package main

// The preserved runner is the single file-log owner for itself and its children.
// Scripts append only their own bootstrap messages, before this binary can run.
import (
	"bytes"
	"fmt"
	"io"
	"os"
	"regexp"
	"strings"
	"sync"
	"time"

	"archivecenter2/goservice/internal/diagnostics"
)

type startupLog struct {
	mu       sync.Mutex
	file     io.WriteCloser
	stage    string
	ready    bool
	out, err *startupStream
}

type startupStream struct {
	owner        *startupLog
	screen       io.Writer
	pending      []byte
	privateToken bool
	long         bool // the current line was already written in part
	skip         bool // the rest of the current line is not written
	retry        int  // length of pending at which a cut is looked for again
}

// A line is redacted and written whole up to startLineLimit. Of a longer one
// the beginning is written as soon as it can be cut outside every credential;
// startLineCarry bytes always stay back, so a credential up to that length is
// seen whole. A line that offers no such place within startLineHold (one
// credential-like value longer than that) loses its rest.
const (
	startLineLimit = 64 << 10
	startLineCarry = 16 << 10
	startLineHold  = 128 << 10
	startLineStep  = 16 << 10 // most taken into pending at once
	startLineKeep  = 4 << 10  // most buffer kept between lines
	startStageMax  = 512      // most of a stage name taken from a long line
)

const longLineIndent = "    " // the next piece of a long line continues its record (diagnostics.IndentedLog)

func openStartupLog(name string, stdout, stderr io.Writer) (*startupLog, error) {
	f, err := openRotatingLog(name, startLogLimit)
	if err != nil {
		return nil, err
	}
	pruneRotatedLogs(name)
	b := &startupLog{file: f, stage: "업데이트 도구 준비"}
	b.out = &startupStream{owner: b, screen: stdout}
	b.err = &startupStream{owner: b, screen: stderr}
	return b, nil
}

func (s *startupStream) Write(p []byte) (int, error) {
	b := s.owner
	b.mu.Lock()
	defer b.mu.Unlock()
	n, err := s.screen.Write(p)
	for len(p) > 0 {
		piece := p[:min(len(p), startLineStep)]
		end := bytes.IndexByte(piece, '\n')
		if end >= 0 {
			piece = piece[:end+1]
		}
		p = p[len(piece):]
		if !s.skip {
			s.pending = append(s.pending, piece...)
		}
		if end >= 0 {
			s.endLine()
		} else {
			s.writeLongLine()
		}
	}
	return n, err
}

// endLine records what is left of the current line (all of it, unless the
// line was long) and starts the next one.
func (s *startupStream) endLine() {
	if !s.skip && len(s.pending) > 0 {
		s.record(string(s.pending))
	}
	s.long, s.skip, s.retry = false, false, 0
	s.clear()
}

func (s *startupStream) clear() {
	s.pending = s.pending[:0]
	if cap(s.pending) > startLineKeep {
		s.pending = nil
	}
}

// writeLongLine writes the beginning of a line that outgrew startLineLimit
// before its end arrived.
func (s *startupStream) writeLongLine() {
	for len(s.pending) > max(startLineLimit, s.retry) {
		line := string(s.pending)
		if !s.long && (s.hidden(line) || s.hiddenTokenFile(line)) {
			s.skip = true
			s.clear()
			return
		}
		head, cut := diagnostics.RedactedPrefix(line, startLineCarry)
		if cut == 0 {
			if len(s.pending) <= startLineHold {
				s.retry = len(s.pending) + startLineStep
				return
			}
			head = "[너무 긴 값이 있어 이 줄의 나머지는 시작 로그에 기록하지 않습니다.]"
			s.skip = true
		}
		if s.long {
			head = longLineIndent + head
		} else if cut != 0 {
			b, before := s.owner, s.owner.stage
			b.stages(head)
			if b.stage != before && len(b.stage) > startStageMax { // head is redacted: a cut leaks nothing
				b.stage = strings.ToValidUTF8(b.stage[:startStageMax], "")
			}
		}
		s.write(head + "\n")
		s.long, s.retry = true, 0
		if s.skip {
			s.clear()
			return
		}
		s.pending = s.pending[:copy(s.pending, s.pending[cut:])]
	}
}

var tokenRecord = regexp.MustCompile(`^(?:\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} )?새 접속 토큰이 만들어졌습니다\.`)
var tokenFileRecord = regexp.MustCompile(`^(?:\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} )?access token: .* \(ends with `)
var tokenFileStart = regexp.MustCompile(`^(?:\d{4}/\d{2}/\d{2} \d{2}:\d{2}:\d{2} )?access token: `)

// hidden: the line belongs to the token notice and is not recorded. Only the
// backend's own token records (a record of their own, not text quoted inside
// an error) hide what follows.
func (s *startupStream) hidden(line string) bool {
	if tokenRecord.MatchString(line) {
		s.privateToken = true
		s.write("접속 토큰은 화면에만 표시하며 시작 로그에는 기록하지 않습니다.\n")
		return true
	}
	if tokenFileRecord.MatchString(line) {
		s.writeTokenFileNotice()
		return true
	}
	if s.privateToken {
		if !strings.HasPrefix(strings.TrimSpace(line), "(파일:") {
			return true
		}
		s.privateToken = false
	}
	return false
}

// hiddenTokenFile: a token record so long that its token part has not
// arrived yet.
func (s *startupStream) hiddenTokenFile(line string) bool {
	if !tokenFileStart.MatchString(line) {
		return false
	}
	s.writeTokenFileNotice()
	return true
}

func (s *startupStream) writeTokenFileNotice() {
	s.write("접속 토큰 정보는 화면에만 표시하며 시작 로그에는 기록하지 않습니다.\n")
}

func (s *startupStream) record(line string) {
	if s.long {
		s.write(longLineIndent + diagnostics.Redact(line))
		return
	}
	if s.hidden(line) {
		return
	}
	s.owner.stages(line)
	s.write(diagnostics.Redact(line))
}

// stages takes the startup stage from a record.
func (b *startupLog) stages(line string) {
	// an indented line continues the record above it (diagnostics.IndentedLog);
	// text quoted inside an error is never a startup stage
	if strings.HasPrefix(line, " ") {
		return
	}
	if i := strings.Index(line, "[시작] "); i >= 0 {
		b.stage = strings.TrimSpace(line[i+len("[시작] "):])
		b.ready = false
	} else if i := strings.Index(line, "/5]"); i >= 0 {
		b.stage = strings.TrimSpace(line[i+len("/5]"):])
	}
	if strings.Contains(line, "[준비 완료]") {
		b.ready = true
	}
}

// write puts already redacted text in the log file.
func (s *startupStream) write(text string) {
	if _, err := io.WriteString(s.owner.file, text); err != nil {
		// A full disk must not terminate an otherwise healthy backend.
		fmt.Fprintln(s.screen, "시작 로그를 쓰지 못했습니다:", err)
	}
}

func (b *startupLog) heartbeat() {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.ready {
		return
	}
	line := fmt.Sprintf("아직 진행 중입니다: %s (백신 검사 등으로 늦어질 수 있어요).\n", b.stage)
	fmt.Fprint(b.err.screen, line)
	fmt.Fprint(b.file, diagnostics.Redact(line))
}

func (b *startupLog) progress() func() {
	done, stopped := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(stopped)
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ticker.C:
				b.heartbeat()
			case <-done:
				return
			}
		}
	}()
	return func() { close(done); <-stopped }
}

func (b *startupLog) close() {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, s := range []*startupStream{b.out, b.err} {
		s.endLine()
	}
	b.file.Close()
}

func (b *startupLog) failure(err error) {
	b.mu.Lock()
	stage := b.stage
	b.mu.Unlock()
	code := exitCode(err)
	if code < 0 {
		code = 1
	}
	fmt.Fprintf(b.err, "오류: %s에서 멈췄습니다. 종료 코드: %d\n", stage, code)
	fmt.Fprintln(b.err, "실행 파일이 없거나 열리지 않으면 압축을 모두 풀었는지, 백신 차단·격리를 확인해 주세요. 접근 거부는 파일을 사용하는 프로그램을 확인한 뒤 다시 실행해 주세요.")
	fmt.Fprintln(b.err, "포트 사용 중이면 이미 켜진 시작 창을 확인하세요. MariaDB 내려받기 오류는 인터넷 연결과 디스크 공간을 확인해 주세요.")
	fmt.Fprintln(b.err, "시작 로그:", os.Getenv("AC2_START_LOG"))
}
