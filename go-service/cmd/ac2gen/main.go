// Command ac2gen replays a stored chat through generation, turn by turn:
// each turn's model input is built from what earlier turns stored (production
// reads), the model is called (or its saved answer reused), and the result is
// stored. Model answers are saved under -cache so reruns do not call again.
package main

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"flag"
	"fmt"
	"log"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"archivecenter2/goservice/internal/embed"
	"archivecenter2/goservice/internal/generate"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

type logRow struct {
	ID        string `json:"id"`
	Session   string `json:"chat_session_id"`
	TurnIndex string `json:"turn_index"`
	Role      string `json:"role"`
	Content   string `json:"content"`
}

type cached struct {
	Model        string  `json:"model"`
	PromptSHA    string  `json:"prompt_sha"`
	Session      string  `json:"session,omitempty"` // set for a log of several sessions
	Call         int     `json:"call,omitempty"`    // set for a turn read in several calls
	Content      string  `json:"content"`
	Thinking     string  `json:"thinking,omitempty"`
	PromptTokens int     `json:"prompt_tokens"`
	OutputTokens int     `json:"output_tokens"`
	Seconds      float64 `json:"seconds"`
}

// replayLog is one chat of the log file.
type replayLog struct {
	id   string // its chat_session_id
	key  string // the stored session it is replayed as
	dir  string // its saved answers' folder under the model's
	rows []logRow
}

// splitSessions separates the log's chats, each with its rows in turn order.
// A log of one chat keeps the session name and the folder it always had.
func splitSessions(rows []logRow) []replayLog {
	var logs []replayLog
	at := map[string]int{}
	for _, r := range rows {
		i, ok := at[r.Session]
		if !ok {
			i = len(logs)
			at[r.Session] = i
			logs = append(logs, replayLog{id: r.Session, key: "chat:replay"})
		}
		logs[i].rows = append(logs[i].rows, r)
	}
	for i := range logs {
		if len(logs) > 1 {
			sum := sha256.Sum256([]byte(logs[i].id))
			tag := hex.EncodeToString(sum[:8])
			logs[i].key, logs[i].dir = "chat:replay-"+tag, "session-"+tag
		}
		rows := logs[i].rows
		sort.SliceStable(rows, func(a, b int) bool {
			ta, _ := strconv.Atoi(rows[a].TurnIndex)
			tb, _ := strconv.Atoi(rows[b].TurnIndex)
			if ta != tb {
				return ta < tb
			}
			return rows[a].Role == "user" && rows[b].Role != "user"
		})
	}
	return logs
}

// readLogs reads the log file; nothing is opened or written before it reads.
func readLogs(path string) ([]replayLog, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rows []logRow
	if err := json.Unmarshal(b, &rows); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(rows) == 0 {
		return nil, fmt.Errorf("%s: no rows", path)
	}
	return splitSessions(rows), nil
}

// session is the chat as the host would show it, turn by turn, with its
// turns by replay number (their position, from 1).
func (l replayLog) session() (*lifecycle.Session, map[int]*lifecycle.Turn) {
	sess := lifecycle.NewSession(l.key)
	var host []lifecycle.Row
	for _, r := range l.rows {
		role := "char"
		if r.Role == "user" {
			role = "user"
		}
		host = append(host, lifecycle.Row{Index: len(host), ChatID: "m" + r.ID, Role: role, Data: r.Content})
		if role == "char" {
			sess.Apply(lifecycle.Snapshot{SessionKey: sess.Key, Source: lifecycle.SourceOutputEvent, Rows: append([]lifecycle.Row(nil), host...), TargetIndex: len(host) - 1})
		}
	}
	turnOf := map[int]*lifecycle.Turn{}
	for i, t := range sess.ActiveTurns() {
		turnOf[i+1] = t
	}
	return sess, turnOf
}

// promptStore is the database with this run's own critic instructions: the
// saved setting, which the backend of the same database reads, is not touched.
type promptStore struct {
	*store.DB
	instructions string
}

func (s promptStore) CriticPrompt() (string, error) { return s.instructions, nil }

func main() {
	dsn := flag.String("dsn", "", "MariaDB DSN of the ac2 database")
	logs := flag.String("logs", "", "chat_logs JSON (rows of chat_session_id, turn_index, role, content)")
	from := flag.Int("from", 1, "first turn (of each session)")
	to := flag.Int("to", 1, "last turn (of each session; in a log of several, a shorter one ends at its last)")
	model := flag.String("model", "deepseek-v4.1-flash:cloud", "Ollama model")
	think := flag.String("think", "low", "think setting: low|medium|high|true|false")
	ollama := flag.String("ollama", "http://127.0.0.1:11434", "Ollama URL")
	cacheDir := flag.String("cache", "gen-cache", "saved model answers")
	replayOnly := flag.Bool("replay-only", false, "never call the model; fail on a missing saved answer")
	// for measuring a change of the model input against answers already
	// saved: the turn's newest saved answer is used whatever its prompt was
	// (the stored items then come from those answers, not from new input)
	byTurn := flag.Bool("answers-by-turn", false, "reuse each turn's newest saved answer regardless of the prompt; never call the model")
	reportPath := flag.String("report", "", "write one JSON line per turn (sizes of the model input) to this file")
	embedModel := flag.String("embed-model", "", "Voyage model: index each made turn (key from VOYAGE_API_KEY); empty = no vectors")
	indexAtEnd := flag.Bool("index-at-end", false, "with -embed-model: index every current job once at the end (fewer requests) instead of each turn")
	// 1.3 measurement: the request without the structure rules and KNOWN
	// sections, and the instructions of an earlier version from a file
	structure := flag.Bool("structure", true, "add the 1.3 structure rules and KNOWN sections")
	instr := flag.String("instructions", "", "file whose text replaces the critic instructions for this run only (the saved setting is not changed)")
	flag.Parse()
	generate.Structure, memory.KnownSections = *structure, *structure

	replays, err := readLogs(*logs)
	if err != nil {
		log.Fatal(err)
	}
	var instructions []byte
	if *instr != "" {
		if instructions, err = os.ReadFile(*instr); err != nil {
			log.Fatal(err)
		}
	}
	db, err := store.Open(*dsn)
	if err != nil {
		log.Fatal(err)
	}
	var st generate.Store = db
	if *instr != "" {
		st = promptStore{db, string(instructions)}
	}
	var thinkVal any = *think
	switch *think {
	case "true":
		thinkVal = true
	case "false":
		thinkVal = false
	}
	modelDir := filepath.Join(*cacheDir, strings.NewReplacer(":", "_", "/", "_").Replace(*model))
	var made []memory.Source // every turn up to -to, for -index-at-end
	for _, l := range replays {
		sess, turnOf := l.session()
		last, label := *to, ""
		if len(replays) > 1 {
			last, label = min(last, len(turnOf)), "["+l.id+"] "
			fmt.Printf("%sreplayed as %s, T%d-T%d\n", label, l.key, *from, last)
		}
		cp := &cachedProvider{inner: provider.Ollama{URL: *ollama, Model: *model, Think: thinkVal}, model: *model,
			dir: filepath.Join(modelDir, l.dir), byTurn: *byTurn, replayOnly: *replayOnly || *byTurn}
		if l.dir != "" {
			cp.session = l.id
		}
		for n := *from; n <= last; n++ {
			t := turnOf[n]
			if t == nil {
				log.Fatalf("%sno turn %d", label, n)
			}
			src := memory.SourceOf(sess.Key, t)
			// what earlier turns stored, through the production reads
			var earlier []memory.Source
			for m := 1; m < n; m++ {
				earlier = append(earlier, memory.SourceOf(sess.Key, turnOf[m]))
			}
			cp.begin(n, len(memory.ReplyParts(memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(src)))))
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Minute)
			r, err := generate.Turn(ctx, st, cp, *model, earlier, src)
			cancel()
			if err != nil {
				log.Fatalf("%sT%d: %v", label, n, err)
			}
			// index also a turn made before (a failed index is filled by a rerun)
			if *embedModel != "" && !*indexAtEnd {
				v := provider.Voyage{Model: *embedModel, Key: os.Getenv("VOYAGE_API_KEY")}
				ictx, icancel := context.WithTimeout(context.Background(), 5*time.Minute)
				ir, err := embed.Index(ictx, db, v, *embedModel, []int64{r.Job}, 64)
				icancel()
				fmt.Printf("%sT%d vectors: memories %d reused %d embedded %d requests %d tokens %d err %v\n", label, n, ir.Memories, ir.Reused, ir.Embedded, ir.Requests, ir.Tokens, err)
			}
			if r.Done {
				fmt.Printf("%sT%d done already\n", label, n)
				continue
			}
			if *reportPath != "" {
				row := map[string]any{"turn": n, "prompt_bytes": len(r.Prompt), "known_bytes": len(r.Known),
					"known_lines": strings.Count(r.Known, "\n"), "names": len(r.Selection.Names), "memories": len(r.Selection.Memories),
					"stored_memories": r.KnownItems, "answer": filepath.Base(cp.last)}
				if cp.session != "" {
					row["session"] = cp.session
				}
				line, _ := json.Marshal(row)
				f, err := os.OpenFile(*reportPath, os.O_CREATE|os.O_APPEND|os.O_WRONLY, 0o644)
				if err != nil {
					log.Fatal(err)
				}
				f.Write(append(line, '\n'))
				f.Close()
			}
			fmt.Printf("%sT%d prompt %dB known %d items | tokens in %d out %d | %.1fs | entities %d memories %d scenes %d links %d | notes %d %v\n",
				label, n, len(r.Prompt), len(r.Selection.Names)+len(r.Selection.Memories), r.Result.PromptTokens, r.Result.OutputTokens, r.Result.Seconds,
				len(r.Output.Entities), len(r.Output.Memories), len(r.Output.Scenes), len(r.Output.Links), len(r.Notes), r.Notes)
		}
		for n := 1; n <= last && turnOf[n] != nil; n++ {
			made = append(made, memory.SourceOf(sess.Key, turnOf[n]))
		}
	}
	if *embedModel != "" && *indexAtEnd {
		jobs, err := db.CurrentJobs(made)
		if err != nil {
			log.Fatal(err)
		}
		v := provider.Voyage{Model: *embedModel, Key: os.Getenv("VOYAGE_API_KEY")}
		ctx, cancel := context.WithTimeout(context.Background(), 30*time.Minute)
		ir, err := embed.Index(ctx, db, v, *embedModel, jobs, 64)
		cancel()
		fmt.Printf("vectors T1-T%d: jobs %d memories %d reused %d embedded %d requests %d tokens %d err %v\n", *to, len(jobs), ir.Memories, ir.Reused, ir.Embedded, ir.Requests, ir.Tokens, err)
	}
}

// cachedProvider answers from saved answers, calling the model (and saving
// its answer) only for a prompt not saved before.
type cachedProvider struct {
	inner      generate.Provider
	model, dir string
	session    string // recorded in the answers of a log of several sessions
	byTurn     bool   // the turn's newest saved answer, whatever its prompt
	replayOnly bool
	turn       int
	parts      int             // the parts the turn's reply is read in, a call each
	call       int             // the calls made for the turn so far
	used       map[string]bool // the answer files used for the turn
	asked      map[string]bool // the prompts (hashes) sent for the turn
	last       string          // the answer file used last
}

// begin starts a turn whose reply is read in this many parts.
func (c *cachedProvider) begin(turn, parts int) {
	c.turn, c.parts, c.call, c.last = turn, parts, 0, ""
	c.used, c.asked = map[string]bool{}, map[string]bool{}
}

// Chat is the turn's next call. A turn makes several when its reply is long
// (one per part) or an answer came broken (the same prompt again), so an
// answer is saved under its call and no saved answer serves two calls.
func (c *cachedProvider) Chat(ctx context.Context, prompt string) (provider.Result, error) {
	c.call++
	sum := sha256.Sum256([]byte(prompt))
	sha := hex.EncodeToString(sum[:8])
	c.last = answerFile(c.dir, c.turn, c.call, sha)
	if c.byTurn {
		f, err := c.newestAnswer(c.asked[sha])
		if err != nil {
			return provider.Result{}, err
		}
		c.last = f
	} else if _, err := os.Stat(c.last); err != nil {
		// saved before the calls were told apart
		if f := answerFile(c.dir, c.turn, 1, sha); c.call > 1 && !c.used[f] {
			if _, err := os.Stat(f); err == nil {
				c.last = f
			}
		}
	}
	c.used[c.last], c.asked[sha] = true, true
	var saved cached
	if b, err := os.ReadFile(c.last); err == nil {
		if err := json.Unmarshal(b, &saved); err != nil {
			return provider.Result{}, err
		}
		return provider.Result{Content: saved.Content, Thinking: saved.Thinking, PromptTokens: saved.PromptTokens, OutputTokens: saved.OutputTokens, Seconds: saved.Seconds}, nil
	}
	if c.replayOnly {
		return provider.Result{}, fmt.Errorf("no saved answer %s", c.last)
	}
	res, err := c.inner.Chat(ctx, prompt)
	if err != nil {
		return res, err
	}
	os.MkdirAll(c.dir, 0o755)
	answer := cached{Model: c.model, PromptSHA: sha, Session: c.session, Content: res.Content, Thinking: res.Thinking, PromptTokens: res.PromptTokens, OutputTokens: res.OutputTokens, Seconds: res.Seconds}
	if c.call > 1 {
		answer.Call = c.call
	}
	b, _ := json.MarshalIndent(answer, "", " ")
	return res, os.WriteFile(c.last, b, 0o644)
}

// answerFile names the saved answer of a turn's call: the first as every
// answer was named before, the others with their number.
func answerFile(dir string, turn, call int, sha string) string {
	if call > 1 {
		return filepath.Join(dir, fmt.Sprintf("T%03d-c%02d-%s.json", turn, call, sha))
	}
	return filepath.Join(dir, fmt.Sprintf("T%03d-%s.json", turn, sha))
}

// newestAnswer is the most recently saved answer of the turn's present call,
// whatever its prompt was. A long reply's answers saved before the calls
// were told apart are one file per part, in the order they came; with more
// or fewer files than parts nothing tells whose they are. again: this prompt
// was sent before in the turn (its answer came broken); those files hold one
// answer per prompt.
func (c *cachedProvider) newestAnswer(again bool) (string, error) {
	first := savedAnswers(c.dir, fmt.Sprintf("T%03d-", c.turn))
	if c.parts > 1 && len(savedAnswers(c.dir, fmt.Sprintf("T%03d-c02-", c.turn))) == 0 {
		if len(first) != c.parts {
			return "", fmt.Errorf("T%d is read in %d parts, but %d saved answers name no part (%s)", c.turn, c.parts, len(first), c.dir)
		}
		if again || c.call > len(first) {
			return "", fmt.Errorf("no saved answer of call %d of T%d in %s", c.call, c.turn, c.dir)
		}
		return first[c.call-1], nil
	}
	files := first
	if c.call > 1 {
		files = savedAnswers(c.dir, fmt.Sprintf("T%03d-c%02d-", c.turn, c.call))
	}
	if len(files) == 0 {
		return "", fmt.Errorf("no saved answer of call %d of T%d in %s", c.call, c.turn, c.dir)
	}
	return files[len(files)-1], nil
}

// savedAnswers are the answer files named prefix and a prompt's hash, the
// oldest first.
func savedAnswers(dir, prefix string) []string {
	entries, _ := os.ReadDir(dir)
	var files []string
	saved := map[string]time.Time{}
	for _, e := range entries {
		sha, ok := strings.CutPrefix(e.Name(), prefix)
		if !ok || !strings.HasSuffix(sha, ".json") || strings.Contains(sha, "-") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		f := filepath.Join(dir, e.Name())
		files = append(files, f)
		saved[f] = info.ModTime()
	}
	sort.SliceStable(files, func(i, j int) bool { return saved[files[i]].Before(saved[files[j]]) })
	return files
}
