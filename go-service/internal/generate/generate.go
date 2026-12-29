// Package generate makes the memory of confirmed turns: it builds the model
// input from what earlier turns stored, calls the provider, and stores the
// result with its source. A Worker runs it outside the observation path, so
// waiting for the model never holds observation processing.
package generate

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/provider"
	"archivecenter2/goservice/internal/store"
)

// Provider is the model call.
type Provider interface {
	Chat(ctx context.Context, prompt string) (provider.Result, error)
}

// Store is the part of store.DB generation uses.
type Store interface {
	JobFor(src memory.Source) (store.Job, error)
	CurrentJobs(sources []memory.Source) ([]int64, error)
	KnownFor(sources []memory.Source) (memory.Known, error)
	SaveGeneration(j store.Job, g store.Generation) ([]string, error)
	FailJob(j store.Job, model, request, readItems, reason string, retryAt time.Time) error
	KeepResponse(j store.Job, model, request, readItems, response string) error
	StartAttempt(j store.Job) error
	KeepUnreadable(j store.Job, model, request, readItems, response string, notes []string, retryAt time.Time) error
	DoneKeys(session string) (map[string]bool, error)
	LoadSession(key string) (*lifecycle.Session, bool, error)
	SessionKeys() ([]string, error)
	Grant(session string, srcs []memory.Source) error
	Grants(session string) (map[int]bool, error)
	Ungrant(session string, src memory.Source) error
	RearmFailedJobs() (int64, error)
}

// Report is what one turn's generation did.
type Report struct {
	Turn   int
	Job    int64
	Done   bool // the job was already done; nothing was called
	Reused bool // the answer received on an earlier run was stored; nothing was called
	// CallFailed: the model call itself failed (no answer came: a 429, a
	// timeout, the provider down), as against an answer that came broken
	CallFailed bool
	// Answer is the answer in hand (received now or earlier); when storing
	// it failed, the caller keeps it for the next run
	Answer          *Answer
	Prompt          string
	Known           string
	Selection       memory.Selection
	PromptBudgets   []PromptBudgetBreakdown
	KnownItems      int // stored memories the selection read from
	Result          provider.Result
	Output          memory.Output
	Notes           []string // parse and save diagnostics
	undoAttempts    *int     // pre-reset attempt count for an interrupted, unfinished answer
	storeReadFailed bool     // folding the answer failed while reading the store
}

// Turn generates the memory of one turn. earlier are the sources of the
// turns before it, in order; their current jobs are what the model reads.
func Turn(ctx context.Context, st Store, p Provider, model string, earlier []memory.Source, src memory.Source) (Report, error) {
	return turn(ctx, st, p, model, earlier, 0, src, nil, nil, 0)
}

// errNewer: a newer notice of the chat came before the call began; the
// next run goes on from it.
var errNewer = errors.New("a newer notice of the chat is waiting")

// errAskCancelled: the cold start that asked for the turn was cancelled
// before the turn's first call began; nothing was called or recorded.
var errAskCancelled = errors.New("the cold start that asked for this turn was cancelled")

// errStopped is the cause the worker's runs are cancelled with by Stop.
var errStopped = errors.New("the generation worker is stopping")

// stopped reports whether ctx ended because the worker stops (not a call's
// time limit, a preempted call or a reset).
func stopped(ctx context.Context) bool { return errors.Is(context.Cause(ctx), errStopped) }

type startCheckKey struct{}

// withStartCheck gives a turn a check asked right before a model call
// begins; an error leaves the call unmade.
func withStartCheck(ctx context.Context, check func() error) context.Context {
	return context.WithValue(ctx, startCheckKey{}, check)
}

func startCheck(ctx context.Context) func() error {
	if check, ok := ctx.Value(startCheckKey{}).(func() error); ok {
		return check
	}
	return func() error { return nil }
}

// ErrUnreadable is returned for an answer in which no response object could
// be read; it is kept and read or made again after a wait.
var ErrUnreadable = errors.New("no response object could be read in the answer")

// RetryDelays are the waits after the 1st, 2nd, 3rd... failed call of a job
// (the last one repeats).
var RetryDelays = []time.Duration{time.Minute, 5 * time.Minute, 30 * time.Minute}

// RetryDelay is the wait after the n-th failed call (n from 1).
func RetryDelay(n int) time.Duration {
	if n < 1 { // no call made yet (a read or store failed first)
		n = 1
	}
	if n > len(RetryDelays) {
		n = len(RetryDelays)
	}
	return RetryDelays[n-1]
}

// Answer is a received model answer with what was sent for it.
type Answer struct {
	Model, Request, ReadItems, Response       string
	PromptTokenDelta, OutputTokenDelta        *int
	CacheReadTokenDelta, CacheWriteTokenDelta *int
}

// answerOf is the answer in hand of a job, with the usage not yet stored.
func answerOf(job store.Job, model string, r Report) *Answer {
	return &Answer{Model: model, Request: r.Prompt, ReadItems: r.Known, Response: r.Result.Content,
		PromptTokenDelta: job.PromptTokenDelta, OutputTokenDelta: job.OutputTokenDelta,
		CacheReadTokenDelta: job.CacheReadTokenDelta, CacheWriteTokenDelta: job.CacheWriteTokenDelta}
}

// clearUsage: the job's usage is stored, so the next write adds none again.
func clearUsage(job *store.Job) {
	job.PromptTokenDelta, job.OutputTokenDelta = nil, nil
	job.CacheReadTokenDelta, job.CacheWriteTokenDelta = nil, nil
}

// PromptAssembler owns the critic's instructions, reminder and size budget.
// Its assembled string is the request sent to the provider and the text
// measured by backfill preview.
type PromptAssembler struct {
	instructions string
	custom       bool
	bodyOn       bool
	ceiling      int
	budget       PromptBudgetBreakdown
}

func newPromptAssembler(st Store, ceiling int) (PromptAssembler, error) {
	return newPromptAssemblerContext(context.Background(), st, ceiling)
}

func newPromptAssemblerContext(ctx context.Context, st Store, ceiling int) (PromptAssembler, error) {
	a := PromptAssembler{ceiling: ceiling, budget: PromptBudgetBreakdown{TotalLimitChars: ceiling}}
	text, err := criticPrompt(ctx, st)
	if err != nil {
		return a, err
	}
	if text != "" {
		a.instructions, a.custom = text, true
		a.budget.UserCustomPromptRunes = utf8.RuneCountInString(text)
		a.budget.UserPromptCustomized = true
	}
	structure := memory.CustomPromptStructureRules
	if !a.custom {
		// A controlled A/B runner can opt in by supplying this capability
		// on its store. Generation and backfill preview share the choice.
		if ps, ok := st.(interface{ CriticPromptProfile() string }); ok {
			switch profile := ps.CriticPromptProfile(); profile {
			case memory.PromptProfileCompactT1, memory.PromptProfileCompactT2:
				a.budget.PromptProfile = profile
			}
		}
		a.instructions, structure = memory.InstructionsForProfile(a.budget.PromptProfile)
		a.budget.BaseInstructionRunes = utf8.RuneCountInString(a.instructions)
	}
	on, err := bodyTracking(ctx, st)
	if err != nil {
		return a, err
	}
	if on.Any() {
		a.bodyOn = true
		a.instructions += "\n" + memory.BodyRules
		a.budget.BodyRulesRunes = utf8.RuneCountInString(memory.BodyRules)
	}
	if Structure {
		a.instructions += "\n" + structure
		a.budget.StructureRulesRunes = utf8.RuneCountInString(structure)
	}
	a.budget.StaticPrefixRunes = utf8.RuneCountInString(a.instructions)
	return a, nil
}

func (a PromptAssembler) reminder(src memory.Source, prose string) string {
	reminder := ""
	if !a.custom {
		reminder = memory.ReplyLanguageReminder(src, prose)
	}
	if a.bodyOn {
		reminder = memory.JoinReminders(reminder, memory.BodyReminder)
	}
	return reminder
}

func (a PromptAssembler) assemble(src memory.Source, known, text, reminder string) string {
	return memory.PromptWithReminder(src, known, a.instructions, text, reminder)
}

func (a PromptAssembler) measure(src memory.Source, known, text, reminder string) (int, int) {
	prompt := a.assemble(src, known, text, reminder)
	return len([]rune(prompt)), estimateTokens(prompt)
}

func marshalPromptJSON(v any) []byte {
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimSuffix(b.Bytes(), []byte("\n"))
}

func (a PromptAssembler) knownBudget(src memory.Source, text, reminder string) int {
	if a.ceiling <= 0 {
		return 0
	}
	bare := len([]rune(a.assemble(src, "x", text, reminder))) - 1
	return max(a.ceiling-bare, 1)
}

func (a PromptAssembler) selectKnown(src memory.Source, known memory.Known, text string, earlier []string, reminder string) (memory.Selection, string, int) {
	sel, left := memory.SelectWithin(known, text, earlier, a.knownBudget(src, text, reminder))
	return sel, memory.RenderKnown(sel, memory.Superseded(known)), left
}

// turn is Turn with an answer the caller still holds from an earlier run
// whose stores all failed (the job was not marked received): it is stored
// without calling the model again. newer, when set, reports a newer notice
// of the chat; it is asked where a new model call would begin (after the
// input is read and built), and the call is left to the run of the newer
// notice. An answer in hand is stored as before. knownMax is the ceiling on
// the whole request, in chars (0 = none; the critic setting known_chars).
// Beta 0.0.1 had left it unapplied; it applies again (a tester's 3,000-char
// setting changed nothing), on the whole request since 1.0.8 (a long reply
// alone took 15,000-25,000 chars): the stored memory gets what the rest
// leaves, through memory.SelectWithin. past: how many of earlier, from the
// start, are an attached past (C22); the prompt then numbers turns in story
// order (the past 1..past, the chat's own turns after it), as injection
// does.
func turn(ctx context.Context, st Store, p Provider, model string, earlier []memory.Source, past int, src memory.Source, held *Answer, newer func() bool, knownMax int) (r Report, resultErr error) {
	r.Turn = src.Turn
	readKnown := func() (memory.Known, error) {
		return knownForRead(ctx, st, earlier, past)
	}
	job, err := jobFor(ctx, st, src)
	if err != nil {
		return r, err
	}
	r.Job = job.ID
	if job.State == "done" {
		r.Done = true
		return r, nil
	}
	var keepNote []string
	if job.State == "unreadable" && held == nil {
		// read it again first (a later parser may read it); made again only
		// when it is still unreadable (it stays in unread_answers)
		if out, notes := memory.Parse(memory.FinalOutput(job.Response)); !needsCall(out, notes, false) {
			held = &Answer{Model: job.Model, Request: job.Request, ReadItems: job.ReadItems, Response: job.Response}
		}
	}
	if job.State == "received" && held == nil {
		held = &Answer{Model: job.Model, Request: job.Request, ReadItems: job.ReadItems, Response: job.Response}
	} else if held != nil && job.State != "unreadable" {
		// still not kept: keep it now, then store it
		job.PromptTokenDelta, job.OutputTokenDelta = held.PromptTokenDelta, held.OutputTokenDelta
		job.CacheReadTokenDelta, job.CacheWriteTokenDelta = held.CacheReadTokenDelta, held.CacheWriteTokenDelta
		if err := st.KeepResponse(job, held.Model, held.Request, held.ReadItems, held.Response); err != nil {
			keepNote = append(keepNote, "answer not kept before storing: "+err.Error())
		} else {
			clearUsage(&job)
		}
	}
	if held != nil {
		// the answer came on an earlier run and was not stored: store it,
		// without calling the model again
		model, r.Prompt, r.Known = held.Model, held.Request, held.ReadItems
		r.Result = provider.Result{Content: held.Response}
		r.Reused = true
		// a long reply's parts: their notes are read again from the record
		// (the merged answer no longer carries them)
		keepNote = append(keepNote, partNotes(held.Request)...)
	} else {
		attemptsBefore := job.Attempts
		charged := false
		defer func() {
			if charged && resultErr != nil && r.Answer == nil && errors.Is(context.Cause(ctx), errReset) {
				r.undoAttempts = &attemptsBefore
			}
		}()
		known, err := readKnown()
		if err != nil {
			return r, err
		}
		r.KnownItems = len(known.Memories)
		// generation reads the replies without the model's reasoning
		// envelopes; the stored source keeps them and without markup
		// (HTML a card or plugin put in)
		read := memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(src))
		read.Turn += past // the prompt's number of this turn in story order
		var texts []string
		for _, e := range earlier {
			texts = append(texts, memory.TurnText(memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(e))))
		}
		text := memory.TurnText(read)
		assembler, err := newPromptAssemblerContext(ctx, st, knownMax)
		if err != nil {
			return r, err
		}
		reminder := assembler.reminder(read, memory.KnownProse(known))
		// the ceiling is on the whole request: what the stored memory may
		// take is what the instructions, the turn's text and its date
		// leave; a long reply leaves less (a record that always stays is
		// still shown, so the request can go over by what must stay) the
		// request for one text read as THIS TURN: the stored memory it
		// reads is selected for that text, within the ceiling
		build := func(text string, current, prior int) (memory.Selection, string, string) {
			known1 := assembler.knownBudget(read, text, reminder)
			sel, shown, left := assembler.selectKnown(read, known, text, texts, reminder)
			if left > 0 {
				keepNote = append(keepNote, fmt.Sprintf("request over its ceiling (%d chars, %d for stored memory): %d records not shown", knownMax, known1, left))
			}
			prompt := assembler.assemble(read, shown, text, reminder)
			r.PromptBudgets = append(r.PromptBudgets, assembler.budgetBreakdown(prompt, shown, reminder, known1, current, prior, sel))
			return sel, shown, prompt
		}
		// A worker's Host attempt is counted when it finishes or actually
		// fails. Maintenance can interrupt any part without spending a retry.
		timed, background := p.(timedProvider)
		deferredAttempt := background && provider.IsHostRelay(timed.Provider)
		fail := func(prompt, shown string, err error) (Report, error) {
			if errors.Is(context.Cause(ctx), errReset) {
				r.CallFailed = false
				return r, errReset
			}
			if errors.Is(err, provider.ErrHostRelayPreempted) {
				r.CallFailed = false
				return r, err
			}
			if stopped(ctx) {
				// the backend stops (Worker.Stop) and cut this call off: the
				// turn did not fail. A call already counted is recorded as
				// interrupted, so the turn is not left with its calls used up.
				r.CallFailed = false
				if !deferredAttempt {
					if ferr := st.FailJob(job, model, prompt, shown, interruptedParts, time.Now()); ferr != nil {
						return r, ferr
					}
				}
				return r, errStopped
			}
			if deferredAttempt {
				charged = true
				if err := startAttempt(ctx, st, job); err != nil {
					return r, err
				}
				job.Attempts++
			}
			if ferr := st.FailJob(job, model, prompt, shown, err.Error(), time.Now().Add(RetryDelay(max(1, job.Attempts)))); ferr != nil {
				return r, ferr
			}
			return r, err
		}
		parts := memory.ReplyParts(read)
		if len(parts) == 1 {
			r.Selection, r.Known, r.Prompt = build(text, sourceBodyRunes(read, true), 0)
		} else {
			r.Selection, r.Known, r.Prompt = build(memory.PartText(read, parts, 0, memory.Output{}), sourceBodyRunes(read, false)+utf8.RuneCountInString(parts[0]), 0)
		}
		if newer != nil && newer() {
			return r, errNewer
		}
		// a reply another plugin rewrote with markup only (1.2) gives the
		// critic the exact request an earlier job of this turn sent: that
		// job's answer is stored for this one, without a call. A request
		// that differs in anything (instructions, KNOWN, date, text) is sent
		// as usual; a long reply's parts are always sent. Only an answer
		// that reads whole is reused (a broken one an earlier job accepted
		// after its one more try would make this job unreadable again
		// without a call), recorded under the model that made it.
		reused := false
		begin := startCheck(ctx)
		if len(parts) == 1 {
			if madeBy, resp, found, err := sameRequestAnswer(ctx, st, src, r.Prompt, job.ID); err == nil && found {
				if out, notes := memory.Parse(memory.FinalOutput(resp)); !needsCall(out, notes, false) {
					if err := begin(); err != nil {
						return r, err
					}
					model = madeBy
					r.Result = provider.Result{Content: resp}
					r.Reused, reused = true, true
					// no call: 0 tokens, and no cache count told (2.2), so
					// it is not counted as a call that missed the cache
					zero := 0
					job.PromptTokenDelta, job.OutputTokenDelta = &zero, &zero
					job.CacheReadTokenDelta, job.CacheWriteTokenDelta = nil, nil
					keepNote = append(keepNote, "same request as an earlier job of this turn: its answer was stored, no call")
				}
			}
		}
		// Count only after the gate grants the slot.
		actualStart := false
		callCtx := provider.WithCachePrefix(ctx, assembler.instructions)
		call := func(prompt string) (provider.Result, error) {
			actualStart = false
			return provider.ChatWithStart(callCtx, p, prompt, func() error {
				if err := ctx.Err(); err != nil {
					return err
				}
				// the last point before the call: a turn whose cold start was
				// cancelled while it waited for the slot is not begun
				if err := begin(); err != nil {
					return err
				}
				if !deferredAttempt {
					charged = true
					if err := startAttempt(ctx, st, job); err != nil {
						return err
					}
					job.Attempts++
				}
				actualStart = true
				return nil
			})
		}
		if reused {
			// stored below as a received answer
		} else if len(parts) == 1 {
			r.Result, err = call(r.Prompt)
			addUsage(&job, r.Result)
			if err != nil {
				if !actualStart {
					return r, err
				}
				r.CallFailed = true
				return fail(r.Prompt, r.Known, err)
			}
		} else {
			// a long reply: one call per part, in order, each shown what
			// the earlier parts recorded; the answers are merged into
			// one answer, kept and stored as one
			var outs []memory.Output
			var prompts, shown []string
			var res provider.Result
			var raws []partAnswer
			// the record: each part's request, then each answer as
			// received, under its part (also when a part fails)
			record := func() string {
				a := marshalPromptJSON(raws)
				return strings.Join(prompts, partSeparator) + partAnswers + string(a)
			}
			// The stored checkpoint contains only fully parsed parts; reuse it
			// only for the same model and exact prompt for each completed part.
			var kept []partAnswer
			var keptPrompts []string
			if strings.Contains(job.Notes, interruptedParts) {
				checkpointModel, checkpointRequest, err := interruptedRequest(ctx, st, job)
				if err != nil {
					return r, err
				}
				if checkpointModel == model {
					if i := strings.LastIndex(checkpointRequest, partAnswers); i >= 0 {
						_ = json.Unmarshal([]byte(checkpointRequest[i+len(partAnswers):]), &kept)
						keptPrompts = strings.Split(checkpointRequest[:i], partSeparator)
					}
				}
			}
			checkpoint := func(cause error) (Report, error) {
				if errors.Is(context.Cause(ctx), errReset) {
					return r, errReset
				}
				// Preserve only completed chunks. Failed and interrupted calls are not
				// committed as a complete answer.
				count := len(outs)
				if count > 0 || job.Attempts > 0 {
					var complete []partAnswer
					for _, a := range raws {
						if a.Part <= count {
							complete = append(complete, a)
						}
					}
					data := strings.Join(prompts[:count], partSeparator) + partAnswers + string(marshalPromptJSON(complete))
					if err := st.FailJob(job, model, data, strings.Join(shown[:count], partSeparator), interruptedParts, time.Now()); err != nil {
						return r, err
					}
				}
				r.CallFailed = false
				return r, cause
			}
			for k := range parts {
				prompt, known := r.Prompt, r.Known
				if k > 0 {
					// a newer notice (a reroll, an edit, a delete) is not
					// kept waiting for the rest of this reply
					if newer != nil && newer() {
						return checkpoint(errNewer)
					}
					prior := memory.MergeParts(outs)
					_, known, prompt = build(memory.PartText(read, parts, k, prior), utf8.RuneCountInString(parts[k]), utf8.RuneCount(marshalPromptJSON(prior)))
				}
				prompts = append(prompts, prompt)
				shown = append(shown, known)
				var out memory.Output
				if k < len(keptPrompts) && keptPrompts[k] == prompt {
					var saved *partAnswer
					for i := range kept {
						if kept[i].Part == k+1 {
							saved = &kept[i]
						}
					}
					if saved != nil {
						parsed, notes := memory.Parse(memory.FinalOutput(saved.Answer))
						if !needsCall(parsed, notes, false) {
							raws = append(raws, *saved)
							outs = append(outs, memory.Renumber(parsed, k+1))
							continue
						}
					}
				}
				// A changed part changes all following prompts.
				keptPrompts = nil
				for try := 0; ; try++ {
					if try > 0 && newer != nil && newer() {
						return checkpoint(errNewer)
					}
					got, err := call(prompt)
					addUsage(&job, got)
					if err != nil {
						if errors.Is(err, errAskCancelled) {
							return r, err // nothing begun, nothing recorded
						}
						if !actualStart || stopped(ctx) || errors.Is(err, provider.ErrHostRelayPreempted) || newer != nil && newer() {
							return checkpoint(err)
						}
						r.CallFailed = true
						return fail(record(), strings.Join(shown, partSeparator), err)
					}
					if deferredAttempt {
						charged = true
						if err := st.StartAttempt(job); err != nil {
							return r, err
						}
						job.Attempts++
					}
					res.PromptTokens += got.PromptTokens
					res.OutputTokens += got.OutputTokens
					res.CacheReadTokens += got.CacheReadTokens
					res.CacheWriteTokens += got.CacheWriteTokens
					res.Seconds += got.Seconds
					var notes []string
					var diag memory.ParseDiagnostics
					out, notes, diag = memory.ParseWithDiagnostics(memory.FinalOutput(got.Content))
					if diag.Any() { // the merged answer no longer shows it
						log.Printf("generation turn %d part %d: %s", r.Turn, k+1, diag)
					}
					raws = append(raws, partAnswer{k + 1, got.Content})
					if !needsCall(out, notes, try > 0) {
						break
					}
					if try > 0 {
						// a part read no answer twice: the turn is made again
						// after a wait, all its parts
						return fail(record(), strings.Join(shown, partSeparator), fmt.Errorf("%w (part %d of %d)", ErrUnreadable, k+1, len(parts)))
					}
				}
				outs = append(outs, memory.Renumber(out, k+1))
			}
			merged := marshalPromptJSON(memory.MergeParts(outs))
			res.Content = string(merged)
			r.Result = res
			// the stored response is the merged answer; the record keeps
			// the parts' requests and answers
			r.Prompt = record()
			r.Known = strings.Join(shown, partSeparator)
			keepNote = append(keepNote, partNotes(r.Prompt)...)
		}
		if !reused && deferredAttempt && len(parts) == 1 {
			if err := st.StartAttempt(job); err != nil {
				return r, err
			}
			job.Attempts++
		}
		// kept before storing; if keeping fails, the answer in hand is
		// still stored now
		if err := st.KeepResponse(job, model, r.Prompt, r.Known, r.Result.Content); err != nil {
			keepNote = append(keepNote, "answer not kept before storing: "+err.Error())
		} else {
			clearUsage(&job)
		}
	}
	notes := keepNote
	var parseNotes []string
	var diag memory.ParseDiagnostics
	r.Output, parseNotes, diag = memory.ParseWithDiagnostics(memory.FinalOutput(r.Result.Content))
	if diag.Any() { // counts only: no text of the chat or the answer
		log.Printf("generation turn %d: %s", r.Turn, diag)
	}
	n := job.Attempts
	if n < 1 {
		n = 1
	}
	// a broken answer already made again once: the kept one was broken too
	retried := false
	if job.State == "unreadable" && !r.Reused {
		prev, prevNotes := memory.Parse(memory.FinalOutput(job.Response))
		retried = memory.Damaged(prev, prevNotes)
	}
	if needsCall(r.Output, parseNotes, retried) {
		// nothing could be read: kept, and read or made again after a wait
		// within the job's call limit (a severe loss, not a small error)
		r.Notes = append(notes, parseNotes...)
		if err := st.KeepUnreadable(job, model, r.Prompt, r.Known, r.Result.Content, r.Notes, time.Now().Add(RetryDelay(n))); err != nil {
			// not recorded yet: the answer stays in hand and is recorded on
			// the next run, without a call
			r.Answer = answerOf(job, model, r)
			return r, err
		}
		return r, ErrUnreadable
	}
	r.Answer = answerOf(job, model, r)
	notes = append(notes, parseNotes...)
	// the lists of their own are read into the stored items, and a new
	// current state names the one it replaces (1.3)
	foldCtx := ctx
	finishing := stopped(ctx)
	if finishing {
		foldCtx = context.WithoutCancel(ctx)
	}
	foldKnown, err := knownForRead(foldCtx, st, earlier, past)
	if err != nil && !finishing && stopped(ctx) {
		// A received answer still completes during Stop, even if it was
		// waiting for the records that fold into it when Stop cancelled SQL.
		foldKnown, err = knownForRead(context.WithoutCancel(ctx), st, earlier, past)
	}
	if err != nil {
		r.Notes = notes
		r.storeReadFailed = ctx.Err() == nil
		return r, err
	}
	var foldNotes []string
	r.Output, foldNotes = memory.Fold(r.Output, foldKnown)
	notes = append(notes, foldNotes...)
	saveNotes, err := st.SaveGeneration(job, store.Generation{Model: model, Request: r.Prompt, ReadItems: r.Known, Response: r.Result.Content, Output: r.Output, Notes: notes})
	if err != nil {
		r.Notes = notes
		return r, err
	}
	r.Notes = saveNotes
	return r, nil
}

// Structure adds memory.StructureRules to every generation call (1.3); the
// replay tool turns it off to measure the earlier request.
var Structure = true

// partSeparator joins the requests (and the stored memory shown) of a long
// reply's parts in the job's record.
const partSeparator = "\n\n===== next part =====\n\n"

// partAnswers follows the parts' requests in the record, before the
// answers each part received (a JSON array of partAnswer).
const interruptedParts = "internal split interruption"

const partAnswers = "\n\n===== answers as received =====\n\n"

// partAnswer is one answer a part received, kept in the record.
type partAnswer struct {
	Part   int    `json:"part"`
	Answer string `json:"answer"`
}

// partNotes are a long reply's notes read from its record: how many parts
// it was read in and each part's parse notes, of the answer the part kept
// (its last). The answers are the JSON array after the last partAnswers
// mark (JSON escapes line ends, so no answer holds the mark, and text
// before it is never read as answers); a record of one call gives none.
func partNotes(record string) []string {
	i := strings.LastIndex(record, partAnswers)
	if i < 0 {
		return nil
	}
	var answers []partAnswer
	if json.Unmarshal([]byte(record[i+len(partAnswers):]), &answers) != nil || len(answers) == 0 {
		return nil
	}
	last := map[int]string{}
	n := 0
	for _, a := range answers {
		last[a.Part] = a.Answer
		n = max(n, a.Part)
	}
	notes := []string{fmt.Sprintf("long reply read in %d parts", n)}
	for k := 1; k <= n; k++ {
		_, ns := memory.Parse(memory.FinalOutput(last[k]))
		for _, x := range ns {
			notes = append(notes, fmt.Sprintf("part %d: %s", k, x))
		}
	}
	return notes
}

// timedProvider gives each model call its own time limit.
type timedProvider struct {
	Provider
	limit time.Duration
}

func (t timedProvider) Chat(ctx context.Context, prompt string) (provider.Result, error) {
	return t.ChatWithStart(ctx, prompt, func() error { return nil })
}

func (t timedProvider) ChatWithStart(ctx context.Context, prompt string, start func() error) (provider.Result, error) {
	if context.Cause(ctx) == provider.ErrHostRelayPreempted {
		return provider.Result{}, provider.ErrHostRelayPreempted
	}
	ctx, cancel := context.WithTimeout(ctx, t.limit)
	defer cancel()
	result, err := provider.ChatWithStart(ctx, t.Provider, prompt, start)
	if err != nil && context.Cause(ctx) == provider.ErrHostRelayPreempted {
		return provider.Result{}, provider.ErrHostRelayPreempted
	}
	return result, err
}

// needsCall says an answer is made again rather than stored: no response
// object at all, or (1.1) a broken one from which nothing could be read,
// unless the answer it replaces was broken too (retried); a second broken
// answer is stored as it reads (its notes kept), so a broken answer costs
// one more call at most. Failed calls before it do not count; the job's
// call limit still applies.
func needsCall(out memory.Output, notes []string, retried bool) bool {
	return memory.Unreadable(notes) || (memory.Damaged(out, notes) && !retried)
}

// Worker generates confirmed turns in order within each chat. Different chats
// run independently; indexing runs separately. Notify only records the turns; a
// newer notice of the same chat replaces an older one still waiting.
type Worker struct {
	startMu sync.Mutex   // coordinates entering a run with reset cancellation
	workMu  sync.RWMutex // concurrent runs, exclusive maintenance
	st      Store
	p       Provider
	model   string
	timeout time.Duration
	// Index, when set, indexes the memory of the given jobs (vectors). A
	// failed index is filled on the chat's next run.
	Index func(ctx context.Context, jobs []int64) error
	// Retries is how many more model calls a job gets after a failed one
	// (user setting, default 3); waits between them are RetryDelays.
	Retries int
	// knownMax is the ceiling on the stored memory a call reads (user
	// setting; 0 = none), set by SetKnownMax
	knownMax int
	// Event, when set, hears what happened to a turn, for the status screen:
	// "made", "failed" (err), "given_up" (its calls used up), "indexed" or
	// "index_failed" (err; turn 0: the chat's vectors), "rearmed" (session
	// "", turn = the turns tried again). It is called without the worker's
	// lock.
	Event func(kind, session string, turn int, err error)
	// Progress reports measured HUD phases without changing the existing status
	// event stream (which reports outcomes only).
	Progress func(Progress)
	now      func() time.Time

	mu             sync.Mutex
	maintenance    int // active and waiting maintenance operations
	resetting      int // active and waiting resets
	maintainCancel map[context.Context]context.CancelCauseFunc
	hostCalls      map[string]context.CancelCauseFunc
	cancelDispatch context.CancelCauseFunc // interrupts retry SQL under startMu

	pending  map[string]notice
	order    []string        // chats with a notice, first
	inOrder  map[string]bool // chats in order
	resumed  []string        // chats queued by Resume, after the noticed ones
	resumeAt time.Time       // a failed Resume is tried again then
	wake     chan struct{}

	running             map[string]context.CancelCauseFunc // active generation only, w.mu held
	indexing            map[string]context.CancelCauseFunc // active index runs, w.mu held
	autoChat, autoIndex bool
	maxIndex            int                      // chats indexed at once (0 = no bound), set by SetMaxIndexRunners
	maxRunners          int                      // chats generated at once (0 = no bound), set by SetMaxChatRunners
	indexQueue          map[string][][]int64     // per-chat FIFO, no idle goroutines
	indexRetry          map[string]time.Time     // indexing waits independently of generation
	indexJobs           map[int64]chan struct{}  // shared parent jobs cannot index concurrently
	rearm               bool                     // a rearm waits for the end of the turn under way
	rearmAt             time.Time                // a failed rearm is tried again then
	turnRearms          map[string]*turnRearm    // explicit HUD retries until their reset is stored, handled at the same rearm point
	making              map[string]string        // chat -> source key of the turn its run is making now
	reading             map[*jobsRead]struct{}   // chats whose jobs are being read, to see that a turn was begun meanwhile
	backfills           map[string]*backfillAsks // per chat: the order of the cold start's starts and cancels

	stopping bool                  // Stop was called: no run is admitted any more
	loops    map[*runLoop]struct{} // Run calls going on, for Stop

	done, failed    int
	lastError       string
	backlog         map[string]bool              // chats whose indexing failed
	held            map[string]map[int64]*Answer // answers whose stores all failed, by source and job
	storeFails      map[string]int               // by source: failed stores of the answer in hand since it came
	storeReadFails  map[string]int               // by chat: consecutive store read failures
	indexFails      map[string]int               // by chat: consecutive index failures
	indexFailed     int
	retryAt         map[string]time.Time       // chats with a failed turn waiting for its next call
	last            map[string]notice          // the notice to run again for them
	gaveUp          map[string]map[string]bool // per chat: source keys whose calls are used up
	attemptRestores map[string]attemptRestore  // unfinished calls from a reset that may roll back
}

type attemptRestore struct {
	job    int64
	before int
}

// notice is a chat as the observation path last saw it.
type notice struct {
	turns []memory.ScopedTurn // the chat's read scope as last observed
	// reload: only the chat's key; its turns are read from the store when it
	// runs (a resume after a restart, a retry after a wait)
	reload bool
}

func NewWorker(st Store, p Provider, model string, timeout time.Duration) *Worker {
	return &Worker{st: st, p: p, model: model, timeout: timeout, pending: map[string]notice{}, inOrder: map[string]bool{}, backlog: map[string]bool{}, held: map[string]map[int64]*Answer{}, storeFails: map[string]int{}, wake: make(chan struct{}, 1),
		running: map[string]context.CancelCauseFunc{}, hostCalls: map[string]context.CancelCauseFunc{}, indexing: map[string]context.CancelCauseFunc{}, indexQueue: map[string][][]int64{}, indexRetry: map[string]time.Time{}, indexJobs: map[int64]chan struct{}{},
		making: map[string]string{}, reading: map[*jobsRead]struct{}{}, backfills: map[string]*backfillAsks{}, loops: map[*runLoop]struct{}{},
		Retries: 3, now: time.Now, retryAt: map[string]time.Time{}, last: map[string]notice{}, gaveUp: map[string]map[string]bool{},
		storeReadFails: map[string]int{}, indexFails: map[string]int{},
		attemptRestores: map[string]attemptRestore{}}
}

// Notify gives a chat's active turns in order (memory.Own) and, for a
// branch, its parent and branch point. It does not block.
func (w *Worker) Notify(session string, turns []memory.ScopedTurn) {
	w.mu.Lock()
	if !w.inOrder[session] { // also a chat queued by Resume: a notice goes first
		w.order = append(w.order, session)
		w.inOrder[session] = true
	}
	w.pending[session] = notice{turns: turns}
	w.resetChatFailureBackoff(session)
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Configure sets the model connection and the retry count the next job
// uses (the settings screen); a nil provider makes generation wait, with
// every notice kept, until one is set.
func (w *Worker) Configure(p Provider, model string, retries int) {
	w.mu.Lock()
	w.p, w.model, w.Retries = p, model, retries
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// Rearm asks for the turns given up to be tried again (the critic was
// changed). The worker does it between chats, so a call of the old critic
// under way ends and counts first: the store resets the attempts, the
// worker forgets the turns given up and the waits, and every chat runs
// again.
func (w *Worker) Rearm() {
	w.mu.Lock()
	w.rearm = true
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// rearmNow does an asked rearm; on a store failure it stays asked and is
// tried again after a wait. It reports whether chats may run now.
func (w *Worker) rearmNow(ctx context.Context) bool {
	if ctx.Err() != nil {
		return false
	}
	w.mu.Lock()
	asked, waiting := w.rearm, !w.rearmAt.IsZero()
	w.mu.Unlock()
	if waiting {
		return false // a failed reset waits for its time (retryDue)
	}
	if !asked {
		return true
	}
	n, err := rearmFailedJobs(ctx, w.st)
	if err != nil {
		if ctx.Err() != nil {
			return false
		}
		w.record(false, err)
		w.mu.Lock()
		w.rearmAt = w.now().Add(RetryDelay(1)) // Run waits for it
		w.mu.Unlock()
		return false
	}
	w.mu.Lock()
	w.rearm, w.rearmAt = false, time.Time{}
	w.gaveUp = map[string]map[string]bool{}
	w.retryAt = map[string]time.Time{}
	w.last = map[string]notice{}
	clear(w.storeReadFails)
	w.mu.Unlock()
	if n > 0 {
		w.event("rearmed", "", int(n), nil)
	}
	w.resume(ctx)
	return true
}

// keep puts a chat's run back in front of the queue, unless a newer notice
// of it is already waiting.
func (w *Worker) keep(session string, n notice) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if _, newer := w.pending[session]; newer {
		return
	}
	w.pending[session] = n
	if !w.inOrder[session] {
		w.order = append([]string{session}, w.order...)
		w.inOrder[session] = true
	}
}

func (w *Worker) active() (Provider, string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.p, w.model
}

// SetKnownMax sets the reading ceiling the next turn uses (the settings
// screen).
func (w *Worker) SetKnownMax(n int) {
	w.mu.Lock()
	w.knownMax = n
	w.mu.Unlock()
}

func (w *Worker) readMax() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.knownMax
}

func (w *Worker) retries() int {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.Retries
}

// Reindex runs a chat again to make the vectors its memories lack (a
// memory's text was edited): only texts without a vector are sent.
func (w *Worker) Reindex(session string) {
	w.mu.Lock()
	w.resetChatFailureBackoff(session)
	if w.Index != nil {
		w.backlog[session] = true
	}
	if _, waiting := w.pending[session]; !waiting {
		w.pending[session] = notice{reload: true}
		if !w.inOrder[session] {
			w.order = append(w.order, session)
			w.inOrder[session] = true
		}
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
}

// resetChatFailureBackoff gives an explicit notice a fresh run. The model's
// retry schedule is stored with its job and still applies.
func (w *Worker) resetChatFailureBackoff(session string) { // w.mu held
	if w.storeReadFails[session] > 0 {
		delete(w.retryAt, session)
		delete(w.last, session)
	}
	delete(w.storeReadFails, session)
	delete(w.indexFails, session)
	delete(w.indexRetry, session)
}

// ChatState is one chat's generation as the status screen shows it.
type ChatState struct {
	Waiting      bool `json:"waiting"`       // a notice waits for its run
	Running      bool `json:"running"`       // being worked on now
	RetryWaiting bool `json:"retry_waiting"` // a failed turn waits for its next call
	GivenUp      int  `json:"given_up"`      // turns whose calls are used up
	// RetryAt is when a chat waiting after a failure runs again (zero when
	// it does not wait)
	RetryAt time.Time `json:"-"`
}

// Chat reports a chat's generation state.
func (w *Worker) Chat(session string) ChatState {
	w.mu.Lock()
	defer w.mu.Unlock()
	_, waiting := w.pending[session]
	_, retry := w.retryAt[session]
	_, indexRetry := w.indexRetry[session]
	return ChatState{Waiting: waiting, Running: w.running[session] != nil, RetryWaiting: retry || indexRetry, GivenUp: len(w.gaveUp[session]), RetryAt: w.retryAt[session]}
}

// Making reports whether the worker is making, or about to make, a chat's
// memory now: a critic is set and the chat's notice waits or its run goes
// on. While a run is being started (or a reset runs) it answers true, so a
// chat handed from its notice to its run is never read as idle; ask again.
// A chat waiting after a failed call is not being made.
func (w *Worker) Making(session string) bool {
	if !w.startMu.TryLock() {
		return true
	}
	defer w.startMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.p == nil {
		return false
	}
	_, waiting := w.pending[session]
	return waiting || w.running[session] != nil
}

// nextRetry is the earliest time a waiting chat may call again.
func (w *Worker) nextRetry() (time.Time, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	first := w.resumeAt
	if !w.rearmAt.IsZero() && (first.IsZero() || w.rearmAt.Before(first)) {
		first = w.rearmAt
	}
	for _, at := range w.retryAt {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	for _, at := range w.indexRetry {
		if first.IsZero() || at.Before(first) {
			first = at
		}
	}
	for _, ask := range w.turnRearms {
		if !ask.at.IsZero() && (first.IsZero() || ask.at.Before(first)) {
			first = ask.at
		}
	}
	return first, !first.IsZero()
}

// retryDue runs again the chats whose wait is over (and Resume, if it
// failed).
func (w *Worker) retryDue() {
	w.retryDueContext(context.Background())
}

func (w *Worker) retryDueContext(ctx context.Context) {
	w.mu.Lock()
	resume := !w.resumeAt.IsZero() && !w.now().Before(w.resumeAt)
	if resume {
		w.resumeAt = time.Time{}
	}
	if !w.rearmAt.IsZero() && !w.now().Before(w.rearmAt) {
		w.rearmAt = time.Time{} // the rearm still asked runs on the next loop
	}
	for s, at := range w.indexRetry {
		if !w.now().Before(at) {
			delete(w.indexRetry, s)
		}
	}
	for _, ask := range w.turnRearms {
		if !ask.at.IsZero() && !w.now().Before(ask.at) {
			ask.at = time.Time{}
		}
	}
	w.mu.Unlock()
	if resume {
		w.resume(ctx)
	}
	w.mu.Lock()
	for s, at := range w.retryAt {
		if w.now().Before(at) {
			continue
		}
		n := w.last[s]
		delete(w.retryAt, s)
		delete(w.last, s)
		// a newer notice waiting is the chat's latest observation; the
		// check and the queueing are one locked step
		if _, newer := w.pending[s]; !newer {
			w.pending[s] = n
			if !w.inOrder[s] {
				w.order = append(w.order, s)
				w.inOrder[s] = true
			}
		}
	}
	w.mu.Unlock()
}

// waitRetry remembers that a chat has a failed turn whose next call may
// start at at.
func (w *Worker) waitRetry(session string, n notice, at time.Time) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if cur, ok := w.retryAt[session]; !ok || at.Before(cur) {
		w.retryAt[session] = at
	}
	w.last[session] = notice{reload: true} // the latest stored state runs then
}

func (w *Worker) waitStoreReadRetry(ctx context.Context, session string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if ctx.Err() != nil {
		return
	}
	w.storeReadFails[session]++
	// A model retry for a later turn cannot bypass a chat-wide SQL outage.
	w.retryAt[session] = w.now().Add(RetryDelay(w.storeReadFails[session]))
	w.last[session] = notice{reload: true}
}

func (w *Worker) storeReadSucceeded(session string) {
	w.mu.Lock()
	delete(w.storeReadFails, session)
	w.mu.Unlock()
}

// brokenAnswer reports whether a failed job's last note says its answer
// came broken (a long reply's part read no answer twice), not that its
// call failed. The note is the error text the worker stored; a provider's
// error starts with its own name and status.
func brokenAnswer(notes string) bool {
	var list []string
	if json.Unmarshal([]byte(notes), &list) != nil || len(list) == 0 {
		return false
	}
	return strings.HasPrefix(list[len(list)-1], ErrUnreadable.Error())
}

// The rules of a turn and its job, shared by a run (chat, callable), the
// cold start's choice (Backfill, BackfillPreview) and its progress
// (TurnStates), so the three never tell different things of one turn.

// readyTurn: a turn is made when the chat went on past it (the next input),
// or when it is asked for (a turn of earlier history, a remake).
func readyTurn(t memory.ScopedTurn, granted map[int]bool) bool {
	return t.Confirmed || (!t.Inherited && granted[t.Source.Turn])
}

// answered: the job's answer is in the store, so it needs no model call: one
// received but not stored yet, or an unreadable one that reads now.
func answered(j store.Job) bool {
	if j.State != "unreadable" {
		return j.State == "received"
	}
	out, notes := memory.Parse(memory.FinalOutput(j.Response))
	return !needsCall(out, notes, false)
}

// spent: the job's calls are used up (not when its last one was interrupted
// from this side).
func spent(j store.Job, retries int) bool {
	return j.Attempts >= 1+retries && !strings.Contains(j.Notes, interruptedParts)
}

// holdOf is until when a failed call (not an answer that came broken) holds
// the chat's calls: until the job's next call, or, given up, as after a
// first failed call (not the longer wait its next call would have had).
// Zero when nothing is held.
func holdOf(j store.Job, retries int, now time.Time) time.Time {
	if j.State != "failed" || !now.Before(j.NextAt) || brokenAnswer(j.Notes) {
		return time.Time{}
	}
	if !spent(j, retries) {
		return j.NextAt
	}
	hold := j.NextAt.Add(RetryDelay(1) - RetryDelay(j.Attempts))
	if !now.Before(hold) {
		return time.Time{}
	}
	return hold
}

// callable reports whether a job may go on now (ok): its calls are not
// used up and its wait after a failed call is over. noCall: what it does
// needs no model call (a received answer, or one read again). hold: until
// when the chat's later turns wait, after this job's model call failed (a
// 429, the provider down; not an answer that came broken), also when the
// job was given up; zero when they need not wait. It is read from the
// stored job, so a newer notice or a restart keeps it (bug report 11-12).
func (w *Worker) callable(session string, n notice, key string, j store.Job) (ok, noCall bool, hold time.Time) {
	if answered(j) {
		return true, true, time.Time{}
	}
	retries := w.retries()
	hold = holdOf(j, retries, w.now())
	if spent(j, retries) {
		w.giveUp(session, key)
		return false, false, hold
	}
	if j.Attempts > 0 && w.now().Before(j.NextAt) {
		w.waitRetry(session, n, j.NextAt)
		return false, false, hold
	}
	w.mu.Lock()
	delete(w.gaveUp[session], key) // e.g. the setting was raised
	w.mu.Unlock()
	return true, false, time.Time{}
}

func (w *Worker) giveUp(session, key string) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.gaveUp[session] == nil {
		w.gaveUp[session] = map[string]bool{}
	}
	w.gaveUp[session][key] = true
}

func (w *Worker) next(generating bool) (string, notice, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !generating {
		// no critic: a chat whose vectors are missing, its notice left in
		// place for the generation to come
		if w.Index == nil {
			return "", notice{}, false
		}
		for _, s := range append(append([]string{}, w.order...), w.resumed...) {
			if t, ok := w.pending[s]; ok && w.backlog[s] {
				delete(w.pending, s)
				return s, t, true
			}
		}
		return "", notice{}, false
	}
	// at the bound the chats stay queued; an ending run wakes the dispatcher
	if w.maxRunners > 0 && len(w.running) >= w.maxRunners || w.autoChat && w.automaticRunnersFull() {
		return "", notice{}, false
	}
	// noticed chats first, then the ones queued by Resume
	for left := len(w.order); left > 0; left-- {
		s := w.order[0]
		w.order = w.order[1:]
		if w.running[s] != nil || w.turnRearmPending(s) {
			w.order = append(w.order, s)
			continue
		}
		delete(w.inOrder, s)
		if t, ok := w.pending[s]; ok {
			delete(w.pending, s)
			return s, t, true
		}
	}
	for left := len(w.resumed); left > 0; left-- {
		s := w.resumed[0]
		w.resumed = w.resumed[1:]
		if w.running[s] != nil || w.turnRearmPending(s) {
			w.resumed = append(w.resumed, s)
			continue
		}
		if t, ok := w.pending[s]; ok {
			delete(w.pending, s)
			return s, t, true
		}
	}
	return "", notice{}, false
}

// chat generates every ready, readable turn not yet done, in order. A turn
// not ready (not confirmed, or a reply not readable yet) is passed over; later turns go on, and it is made when a later notice finds it
// ready. A failed turn is recorded and tried again on a later notice. A
// branch reads its parent's turns up to the branch point first; those are
// the parent's memory and are not made here.
func (w *Worker) chat(ctx context.Context, session string, n notice) {
	defer func() {
		if errors.Is(context.Cause(ctx), errReset) {
			w.keep(session, n)
		}
	}()
	readFailed := func(err error) {
		if ctx.Err() == nil {
			w.record(false, err)
			w.waitStoreReadRetry(ctx, session)
		}
	}
	// this run decides the chat's waits again from the latest observation
	w.mu.Lock()
	delete(w.retryAt, session)
	delete(w.last, session)
	delete(w.gaveUp, session)
	w.mu.Unlock()
	if err := w.restoreAttempts(ctx, session); err != nil {
		readFailed(err)
		return
	}
	if n.reload {
		s, ok, err := loadSession(ctx, w.st, session)
		if err != nil {
			readFailed(err)
			return
		}
		if !ok {
			w.storeReadSucceeded(session)
			return
		}
		n = notice{turns: memory.WithPast(s)}
	}
	done, err := doneKeys(ctx, w.st, session)
	if err != nil {
		readFailed(err)
		return
	}
	// history turns the user asked to make (Backfill), kept in the store
	grants, err := grants(ctx, w.st, session)
	if err != nil {
		readFailed(err)
		return
	}
	// the read scope: a recorded copy of a parent turn is already the
	// parent's source (memory.Own)
	turns := memory.On(n.turns)
	// As AC1, a branch makes only its own memory. A copy read as the
	// parent's source is read from the parent's memory when the parent made
	// it; a copy the parent has not made (the branch went on from the
	// parent's last reply) is made as the branch's own turn.
	parentDone := map[string]map[string]bool{}
	var earlier []memory.Source
	var holdUntil time.Time // a model call failed: later calls wait until then
	past := 0
	for _, t := range turns {
		if t.Past {
			past++
		}
	}
	for _, t := range turns {
		src := t.Source
		if t.Inherited {
			d, ok := parentDone[src.Session]
			if !ok {
				var err error
				if d, err = doneKeys(ctx, w.st, src.Session); err != nil {
					readFailed(err)
					return
				}
				parentDone[src.Session] = d
			}
			if d[src.Key()] {
				earlier = append(earlier, src)
				continue
			}
			src = t.OwnSource()
			if t.Past {
				// an attached past (C22) is read, never made by this chat
				earlier = append(earlier, src)
				continue
			}
		}
		// ready: confirmed by the chat going on (the next input), or a turn
		// of earlier history the user asked to make (Backfill)
		ready := readyTurn(t, grants)
		key := src.Key()
		if ready && !t.Confirmed && !done[key] && src.Readable() {
			// a turn ready only by a grant reads its grant again first: a
			// backfill cancelled while this run went on stops here. A turn
			// asked for meanwhile is made on its own notice's run.
			asked, gerr := w.asked(ctx, session, src.Turn)
			if gerr != nil {
				readFailed(gerr)
				return
			}
			if !asked {
				delete(grants, src.Turn)
				ready = false
			}
		}
		var held *Answer
		var job store.Job
		if ready && src.Readable() && (!done[key] || grants[src.Turn]) {
			j, e := jobFor(ctx, w.st, src)
			if e != nil {
				readFailed(e)
				return
			}
			job = j
			done[key] = j.State == "done"
			w.mu.Lock()
			held = w.held[key][j.ID]
			w.mu.Unlock()
		}
		if done[key] && grants[src.Turn] {
			if uerr := ungrant(ctx, w.st, session, src); uerr != nil {
				readFailed(uerr)
				return
			}
		}
		call, noCall := held != nil, held != nil
		if ready && src.Readable() && !done[key] && held == nil {
			var hold time.Time
			call, noCall, hold = w.callable(session, n, key, job)
			if hold.After(holdUntil) {
				holdUntil = hold
			}
		}
		if ready && src.Readable() && !done[key] && call {
			if !noCall && w.now().Before(holdUntil) {
				// an earlier turn's model call failed (a 429): the later
				// turns' calls wait with it (bug report 11-12)
				w.waitRetry(session, n, holdUntil)
				return
			}
			p, model := w.active()
			timeout := w.timeout
			if c, ok := p.(interface{ CallTimeout() time.Duration }); ok && c.CallTimeout() > 0 {
				timeout = c.CallTimeout()
			}
			// a newer notice of this chat came while this run went on: the
			// next run goes on from it, so a turn the chat no longer has
			// (deleted, rerolled) is not made from this one
			newer := func() bool {
				w.mu.Lock()
				defer w.mu.Unlock()
				_, ok := w.pending[session]
				return ok
			}
			w.mu.Lock()
			rearm := w.rearm || w.turnRearmPending(session)
			w.mu.Unlock()
			if rearm {
				// another critic was saved: the attempts are reset before the
				// next turn is called, then the chat runs again
				w.keep(session, n)
				return
			}
			if p == nil && held == nil {
				// generation was turned off while this run went on: the
				// chat waits, as every notice does, until a critic is set
				w.keep(session, n)
				return
			}
			if ctx.Err() != nil {
				w.keep(session, n)
				return
			}
			// The cancellation spans all parts of the turn. Each call gets
			// its own timeout inside timedProvider.
			tctx, cancel := w.criticContext(ctx, session, p)
			callCtx := provider.WithSession(tctx, strings.TrimPrefix(session, "chat:"))
			if !t.Confirmed {
				// made only because it is asked for: asked once more right
				// before its first call
				callCtx = withStartCheck(callCtx, w.stillAsked(callCtx, session, src.Turn))
			}
			w.beginMaking(session, key)
			w.progress(ctx, "generating", session, src.Turn, src.Key(), nil, nil)
			r, err := turn(callCtx, w.st, timedProvider{p, timeout}, model, earlier, past, src, held, newer, w.readMax())
			cause := context.Cause(tctx)
			cancel()
			w.endMaking(session)
			if errors.Is(err, errAskCancelled) {
				// its cold start was cancelled before the call began; the
				// chat's later turns (confirmed, or asked for by the user)
				// go on
				w.progress(ctx, "generation_finished", session, src.Turn, src.Key(), nil, nil)
				delete(grants, src.Turn)
				earlier = append(earlier, src)
				continue
			}
			if err != nil && (ctx.Err() != nil || errors.Is(cause, provider.ErrHostRelayPreempted) || errors.Is(err, provider.ErrHostRelayPreempted)) {
				// interrupted from this side, not failed: the turn goes on
				// from its stored job (after a stop, at the next start)
				w.mu.Lock()
				if r.Answer != nil {
					w.held[key] = map[int64]*Answer{r.Job: r.Answer}
				}
				if r.undoAttempts != nil {
					w.attemptRestores[session] = attemptRestore{r.Job, *r.undoAttempts}
				}
				w.mu.Unlock()
				w.progress(ctx, "generation_finished", session, src.Turn, src.Key(), nil, nil)
				w.keep(session, n)
				return
			}
			w.progress(ctx, "generation_finished", session, src.Turn, src.Key(), nil, err)
			if errors.Is(err, errNewer) {
				return
			}
			storeReadFailed := r.storeReadFailed || (err != nil && !r.CallFailed && r.Answer == nil && !errors.Is(err, ErrUnreadable))
			w.mu.Lock()
			if err != nil && r.Answer != nil {
				w.held[key] = map[int64]*Answer{r.Job: r.Answer}
			} else if !storeReadFailed {
				delete(w.held, key) // stored, or recorded as unreadable
				delete(w.storeFails, key)
			}
			w.mu.Unlock()
			w.record(err == nil && !r.Done, err)
			switch {
			case err != nil:
				w.event("failed", session, src.Turn, err)
			case !r.Done:
				w.event("made", session, src.Turn, nil)
			}
			if err != nil {
				if storeReadFailed {
					w.waitStoreReadRetry(ctx, session)
					return
				}
				hold, readErr := w.afterFailure(ctx, session, n, src, r, err)
				if readErr != nil {
					readFailed(readErr)
					return
				}
				w.storeReadSucceeded(session)
				if hold.After(holdUntil) {
					holdUntil = hold
				}
			} else {
				w.mu.Lock()
				delete(w.gaveUp[session], key)
				w.mu.Unlock()
				w.storeReadSucceeded(session)
			}
			if err == nil && !r.Done {
				w.queueIndex(session, []int64{r.Job})
			}
			if err == nil && grants[src.Turn] {
				if uerr := ungrant(ctx, w.st, session, src); uerr != nil {
					readFailed(uerr) // made; dropped on the next run
					return
				}
			}
		}
		earlier = append(earlier, src)
		if ctx.Err() != nil {
			return
		}
	}
	w.storeReadSucceeded(session)
}

// beginMaking and endMaking mark the turn a chat's run is making now, from
// before its first call until its result is recorded.
func (w *Worker) beginMaking(session, key string) {
	w.mu.Lock()
	w.making[session] = key
	for read := range w.reading {
		if read.session == session {
			read.begun = true
		}
	}
	w.mu.Unlock()
}

func (w *Worker) endMaking(session string) {
	w.mu.Lock()
	delete(w.making, session)
	w.mu.Unlock()
}

// scopeSources are the sources a read scope's memory can come from: each
// turn's, and for a copy the branch's own (made as the branch's when the
// parent has not made it).
func scopeSources(turns []memory.ScopedTurn) []memory.Source {
	var srcs []memory.Source
	for _, t := range turns {
		srcs = append(srcs, t.Source)
		if t.Inherited {
			srcs = append(srcs, t.OwnSource())
		}
	}
	return srcs
}

// afterFailure decides when a failed turn runs again, without a new notice:
// an answer in hand is stored again after a wait (it needs no model call, so
// the call limit does not apply), at most len(RetryDelays) times, and not
// again when the store refused its values (store.DataError: the same values
// fail the same way; 12-02 a too-long value failed every 60 seconds and held
// the chat's later turns for good); then it is given up until a new notice
// or a restart tries it once more. A failed call waits for the job's next_at
// while calls remain; with calls used up it is reported as given up.
func (w *Worker) afterFailure(ctx context.Context, session string, n notice, src memory.Source, r Report, err error) (hold time.Time, readErr error) {
	if r.Answer != nil {
		key := src.Key()
		w.mu.Lock()
		w.storeFails[key]++
		fails := w.storeFails[key]
		w.mu.Unlock()
		if store.DataError(err) || fails > len(RetryDelays) {
			w.giveUp(session, key)
			w.event("given_up", session, src.Turn, err)
			return time.Time{}, nil
		}
		w.waitRetry(session, n, w.now().Add(RetryDelay(fails)))
		return time.Time{}, nil
	}
	j, err := jobFor(ctx, w.st, src)
	if err != nil {
		return time.Time{}, err
	}
	if r.CallFailed {
		// After a failed call, later turns wait too (including after 429).
		hold = j.NextAt
		if j.Attempts >= 1+w.retries() || !hold.After(w.now()) {
			hold = w.now().Add(RetryDelay(1))
		}
	}
	if spent(j, w.retries()) {
		w.giveUp(session, src.Key())
		// heard here only, where its last call failed; later runs find it
		// given up again
		w.event("given_up", session, src.Turn, nil)
		return hold, nil
	}
	at := j.NextAt
	if !at.After(w.now()) {
		at = w.now().Add(RetryDelay(j.Attempts))
	}
	w.waitRetry(session, n, at)
	return hold, nil
}

func (w *Worker) event(kind, session string, turn int, err error) {
	if w.Event != nil {
		w.Event(kind, session, turn, err)
	}
}

func (w *Worker) record(made bool, err error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.failed++
		w.lastError = err.Error()
	} else if made {
		w.done++
	}
}

// index runs Index on the jobs; a failure puts the chat on the backlog.
func (w *Worker) index(ctx context.Context, session string, jobs []int64) bool {
	if w.Index == nil || len(jobs) == 0 {
		w.indexSucceeded(session)
		return true
	}
	if !w.claimIndex(ctx, jobs) {
		return false
	}
	defer w.releaseIndex(jobs)
	w.progress(ctx, "indexing", session, 0, "", jobs, nil)
	if ctx.Err() != nil {
		return false
	}
	err := w.Index(ctx, jobs)
	if ctx.Err() != nil {
		return false
	}
	w.progress(ctx, "index_finished", session, 0, "", jobs, err)
	if err != nil {
		w.event("index_failed", session, 0, err)
	} else {
		w.event("indexed", session, 0, nil)
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if err != nil {
		w.indexFailed++
		w.lastError = err.Error()
		w.waitIndexRetry(session)
		return false
	}
	delete(w.indexFails, session)
	return true
}

// Resume queues every stored chat after a restart, by key only: each is
// read from the store when it runs, so the turns left to make (confirmed or
// asked for, failed or kept answers, missing vectors) go on without a new
// notice. Only active chats retain execution goroutines. A notice that comes
// later replaces the queued key.
func (w *Worker) Resume() error {
	return w.resume(context.Background())
}

func (w *Worker) resume(ctx context.Context) error {
	keys, err := sessionKeys(ctx, w.st)
	if err != nil {
		w.mu.Lock()
		w.resumeAt = w.now().Add(RetryDelay(1))
		if ctx.Err() != nil {
			w.resumeAt = w.now() // retry when maintenance finishes
		}
		w.mu.Unlock()
		select {
		case w.wake <- struct{}{}:
		default:
		}
		return err
	}
	w.mu.Lock()
	for _, k := range keys {
		if _, waiting := w.pending[k]; !waiting {
			w.resumed = append(w.resumed, k)
			w.pending[k] = notice{reload: true}
		}
		if w.Index != nil {
			w.backlog[k] = true // only texts still without a vector are sent
		}
	}
	w.mu.Unlock()
	select {
	case w.wake <- struct{}{}:
	default:
	}
	return nil
}

// Diagnostics reports generation counts for /diagnostics.
func (w *Worker) Diagnostics() map[string]any {
	w.mu.Lock()
	defer w.mu.Unlock()
	givenUp := 0
	givenUpChats := []map[string]any{}
	for session, keys := range w.gaveUp {
		if len(keys) == 0 {
			continue
		}
		givenUp += len(keys)
		givenUpChats = append(givenUpChats, map[string]any{"chat_id": strings.TrimPrefix(session, "chat:"), "count": len(keys)})
	}
	sort.Slice(givenUpChats, func(i, j int) bool {
		return givenUpChats[i]["chat_id"].(string) < givenUpChats[j]["chat_id"].(string)
	})
	running, indexing := []string{}, []string{}
	for s := range w.running {
		running = append(running, s)
	}
	for s := range w.indexing {
		indexing = append(indexing, s)
	}
	sort.Strings(running)
	sort.Strings(indexing)
	return map[string]any{"generation_runs": w.done, "generation_failures": w.failed, "generation_last_error": w.lastError, "generation_waiting_chats": len(w.pending), "index_failures": w.indexFailed, "index_backlog_chats": len(w.backlog), "generation_retry_waiting_chats": len(w.retryAt), "generation_given_up_turns": givenUp, "generation_given_up_chats": givenUpChats, "generation_retries": w.Retries, "generation_known_max": w.knownMax, "generation_running": len(w.running) != 0,
		"generation_running_chats": len(running), "generation_running_sessions": running, "index_running_chats": len(indexing), "index_running_sessions": indexing, "index_retry_waiting_chats": len(w.indexRetry)}
}

// coldStartStore is the store's record of what the cold start asked for
// (store.DB), apart from what the user asked for by itself: a grant the user
// has is not taken over, and DropColdStartGrants drops none of them.
// RemakeColdStart retires the used-up job of a turn as history and gives it
// a new job and grant, through the usual generation path. A store without it
// (a test double) keeps plain grants.
type coldStartStore interface {
	GrantColdStart(session string, srcs []memory.Source) error
	RemakeColdStart(src memory.Source) error
	DropColdStartGrants(session string, keep func(turn int) bool) (int, error)
}

// jobLister reads a chat's jobs by the source each reads, without creating
// one (store.DB.SourceJobs: SELECT only), so the cold start's choice, its
// preview and its progress write nothing (1.7 라 review BLOCK #2: JobFor's
// INSERT IGNORE). For a store without it (a test double) no turn was called.
type jobLister interface {
	SourceJobs(session string) (map[string]store.Job, error)
}

// TurnState is how a turn stands with the worker.
type TurnState string

const (
	TurnDone    TurnState = "done"     // its memory is made
	TurnRunning TurnState = "running"  // being made now
	TurnWaiting TurnState = "waiting"  // to be made: its turn, or its next call, comes
	TurnGivenUp TurnState = "given_up" // its calls are used up
	// TurnCancelled: neither confirmed nor asked for (any more): not made
	// until the chat goes on past it or it is asked for
	TurnCancelled TurnState = "cancelled"
	// TurnNotEligible: turned off, another chat's, or not readable yet
	TurnNotEligible TurnState = "not_eligible"
)

// TurnStatus is a turn's state with, for a turn given up, why its last call
// failed.
type TurnStatus struct {
	State  TurnState
	Reason string
}

// chatJobs is what a chat's turns are judged by, read at one point.
type chatJobs struct {
	done    map[string]bool // source keys
	granted map[int]bool
	jobs    map[string]store.Job // by source key
	making  map[string]bool      // source keys being made while this was read
	gaveUp  map[string]bool
	moved   bool // a turn of the chat was begun while this was read
	retries int
	now     time.Time
}

// jobsRead is a chat's jobs being read now: begun is set when a turn of that
// chat is begun meanwhile (beginMaking). It is kept only while it is read.
type jobsRead struct {
	session string
	begun   bool
}

func (w *Worker) chatJobs(session string) (chatJobs, error) {
	c := chatJobs{making: map[string]bool{}, gaveUp: map[string]bool{}, retries: w.retries(), now: w.now()}
	look := func() { // w.mu held
		if key := w.making[session]; key != "" {
			c.making[key] = true
		}
		for key := range w.gaveUp[session] {
			c.gaveUp[key] = true
		}
	}
	read := &jobsRead{session: session}
	w.mu.Lock()
	w.reading[read] = struct{}{}
	look()
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		delete(w.reading, read)
		w.mu.Unlock()
	}()
	var err error
	if c.done, err = w.st.DoneKeys(session); err != nil {
		return c, err
	}
	if c.granted, err = w.st.Grants(session); err != nil {
		return c, err
	}
	// last: a turn made meanwhile lost its grant, and its job says done
	if l, ok := w.st.(jobLister); ok {
		if c.jobs, err = l.SourceJobs(session); err != nil {
			return c, err
		}
	}
	w.mu.Lock()
	look()
	c.moved = read.begun
	w.mu.Unlock()
	return c, nil
}

// turnStanding is a turn's state with what the cold start needs of it.
type turnStanding struct {
	TurnStatus
	called bool // its job was called, or holds an answer still to be stored
	remake bool // given up, and it may be made again from the start now
}

// standing is the one judgement of a turn: by the text it has now (its
// current source), so an earlier text's job says nothing of it.
func (c chatJobs) standing(t memory.ScopedTurn) turnStanding {
	if t.Off || t.Inherited || !t.Source.Readable() {
		return turnStanding{TurnStatus: TurnStatus{State: TurnNotEligible}}
	}
	key := t.Source.Key()
	j := c.jobs[key] // the zero job when it has none
	s := turnStanding{called: j.State == "received" || j.Attempts > 0}
	// a job with its last call begun and no result (StartAttempt cleared its
	// next_at) that no run is making was cut off by a crash; when a turn of
	// the chat was begun meanwhile it may be that call, so it is read again
	// later
	cut := j.NextAt.IsZero()
	switch {
	case c.done[key] || j.State == "done":
		s.State = TurnDone
	case c.making[key]:
		s.State, s.called = TurnRunning, true
	case j.State == "received" && c.gaveUp[key]:
		// its answer could not be stored; a new notice tries once more
		s.State = TurnGivenUp
	case !answered(j) && spent(j, c.retries) && !(cut && c.moved):
		s.State, s.Reason = TurnGivenUp, lastNote(j.Notes)
		// a failed call (a 429, the provider down) still holds the chat's
		// calls: the turn is not called again before the hold is over
		s.remake = holdOf(j, c.retries, c.now).IsZero()
	case readyTurn(t, c.granted):
		s.State = TurnWaiting
	default:
		s.State = TurnCancelled
	}
	return s
}

// lastNote is the last note kept with a job, e.g. why its last call failed.
func lastNote(notes string) string {
	var list []string
	if json.Unmarshal([]byte(notes), &list) != nil || len(list) == 0 {
		return ""
	}
	return list[len(list)-1]
}

// TurnStates tells how the chat's own turns stand, by turn, with the same
// judgement as Backfill and BackfillPreview; it only reads. A turn not in it
// is no longer the chat's own. turns is a snapshot of the chat
// (memory.WithPast taken under the observation lock).
func (w *Worker) TurnStates(session string, turns []memory.ScopedTurn) (map[int]TurnStatus, error) {
	c, err := w.chatJobs(session)
	if err != nil {
		return nil, err
	}
	out := map[int]TurnStatus{}
	for _, t := range turns {
		if !t.Inherited { // another chat's turn has that chat's number
			out[t.Source.Turn] = c.standing(t).TurnStatus
		}
	}
	return out, nil
}

// backfillAsks orders what the cold start asks of one chat. Its lock makes a
// start, a cancel and the beginning of an asked turn take turns: a start is
// asked whole or not at all, and after a cancel nothing asked before begins.
// It is taken inside the observation lock (Backfill) and never holds while
// waiting for that lock or for a run. Which turns are the cold start's is
// kept in the store (coldStartStore).
type backfillAsks struct {
	mu      sync.Mutex
	cancels uint64
}

func (w *Worker) asksOf(session string) *backfillAsks {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.backfills == nil {
		w.backfills = map[string]*backfillAsks{}
	}
	a := w.backfills[session]
	if a == nil {
		a = &backfillAsks{}
		w.backfills[session] = a
	}
	return a
}

// stillAsked is the check of a turn made only because it is asked for,
// right before its first call: its grant is still there. Once begun, the
// turn finishes.
func (w *Worker) stillAsked(ctx context.Context, session string, turn int) func() error {
	begun := false
	return func() error {
		if begun {
			return nil
		}
		a := w.asksOf(session)
		a.mu.Lock()
		defer a.mu.Unlock()
		asked, err := w.asked(ctx, session, turn)
		if err != nil {
			return err
		}
		if !asked {
			return errAskCancelled
		}
		begun = true
		return nil
	}
}

// asked reports whether a turn's grant is there now: that one turn is read
// (store.DB.HasGrant), not every grant of the chat for each turn made (M-75).
// For a store without it (a test double) all the grants are read.
func (w *Worker) asked(ctx context.Context, session string, turn int) (bool, error) {
	if st, ok := w.st.(interface {
		HasGrantContext(context.Context, string, int) (bool, error)
	}); ok && useSQLContexts(w.st) {
		return st.HasGrantContext(ctx, session, turn)
	}
	if st, ok := w.st.(interface {
		HasGrant(session string, turn int) (bool, error)
	}); ok {
		return st.HasGrant(session, turn)
	}
	grants, err := grants(ctx, w.st, session)
	return grants[turn], err
}

// BackfillMark is the chat's point in the order of its cancels. A start
// takes it when its request comes and gives it to BackfillSince, so a cancel
// answered in between (while the request's observation is stored) stops it.
func (w *Worker) BackfillMark(session string) uint64 {
	a := w.asksOf(session)
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.cancels
}

// CancelBackfill drops the turns the cold start asked of a chat and answers
// how many. After it returns none of them begins (a turn being made now
// finishes) and no start that came before it asks one. Turns made for
// another reason stay: a turn the chat went on past, and one the user asked
// to make again or to retry by itself. The store keeps who asked, so this
// holds after a restart too.
func (w *Worker) CancelBackfill(session string) (int, error) {
	st, ok := w.st.(coldStartStore)
	if !ok {
		return 0, errors.New("backfill: the store cannot drop the asked turns")
	}
	a := w.asksOf(session)
	a.mu.Lock()
	defer a.mu.Unlock()
	a.cancels++
	// a retry not stored as the user's yet; it is here until it is
	retried := map[int]bool{}
	w.mu.Lock()
	for _, ask := range w.turnRearms {
		if ask.session == session {
			retried[ask.turn] = true
		}
	}
	w.mu.Unlock()
	return st.DropColdStartGrants(session, func(turn int) bool { return retried[turn] })
}

// Backfill makes turns of a chat's earlier history (loaded, never confirmed
// by an output event: a chat opened after install, or rows copied into a
// branch), as AC1's rebuild of missing turns did: at most max of them (0 =
// all), the oldest first or the most recent first (which turns are chosen;
// they are made in story order). It returns the turns it asked for; they are
// made on the worker like any other turn. Call it with the observation lock
// held (pipeline.WithSession), so turns is the chat as last observed and no
// later notice is replaced by an older one.
//
// 1.6 (REQ-v2 7.3): the turns read are the chat's from its first to its
// last (an attached past is its own chat's); a turn whose calls are used up
// is asked too and made again from the start (its job retired, as the remake
// of one turn), so the cold start is the one way back for failed turns. A
// made turn, a turn being made or waiting to retry, a turn turned off and a
// parent's turn are not made twice; a granted turn already being made,
// waiting to retry or held is left out before the order and the limit. A
// confirmed turn without memories whose job was never called (an edited
// reply) is asked like a turn of history.
func (w *Worker) Backfill(session string, turns []memory.ScopedTurn, max int, recentFirst bool) ([]int, error) {
	return w.BackfillSince(session, turns, max, recentFirst, w.BackfillMark(session))
}

// BackfillSince is Backfill for a request that came at mark (BackfillMark):
// when the chat's cold start was cancelled since, it asks nothing.
func (w *Worker) BackfillSince(session string, turns []memory.ScopedTurn, max int, recentFirst bool, mark uint64) ([]int, error) {
	a := w.asksOf(session)
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.cancels != mark {
		return []int{}, nil
	}
	sel, err := w.backfillSelect(session, turns)
	if err != nil {
		return nil, err
	}
	asks, remake := backfillOrder(sel.eligible, max, recentFirst), sel.remake
	var grant []memory.Source
	for _, src := range asks {
		if !remake[src.Key()] {
			grant = append(grant, src)
		}
	}
	// a turn the user asked for by itself and not begun yet stays the user's:
	// a cancel of this start leaves it
	st, ok := w.st.(coldStartStore)
	ask := w.st.Grant
	if ok {
		ask = st.GrantColdStart
	}
	if err := ask(session, grant); err != nil {
		return nil, err
	}
	if len(remake) > 0 {
		if !ok {
			return nil, errors.New("backfill: the store cannot make a turn again")
		}
		for _, src := range asks {
			if !remake[src.Key()] {
				continue
			}
			if err := st.RemakeColdStart(src); err != nil {
				return nil, err
			}
			w.mu.Lock()
			delete(w.gaveUp[session], src.Key())
			w.mu.Unlock()
		}
	}
	want := make([]int, len(asks))
	for i, src := range asks {
		want[i] = src.Turn
	}
	w.mu.Lock()
	_, waiting := w.pending[session]
	w.mu.Unlock()
	if waiting {
		// a notice of this chat waits: it was given later than these turns
		// were read, so it is kept and runs the asked turns
		select {
		case w.wake <- struct{}{}:
		default:
		}
		return want, nil
	}
	w.Notify(session, turns)
	return want, nil
}

// backfillSelection is what the cold start reads of a chat before it asks
// anything: the turns it would ask (in story order, before the order and the
// limit) and how the rest of the chat's own turns stand. It is read only.
type backfillSelection struct {
	eligible   []memory.Source
	remake     map[string]bool // source keys whose calls are used up: made anew
	own        int             // the chat's own turns in its read scope
	made       int             // own turns with done memories
	busy       int             // own turns already on their way (being made, waiting to retry)
	unreadable int             // own turns whose source cannot be read yet
	inherited  int             // read scope turns that are another chat's (branch parent, attached past)
	past       int             // of inherited: an attached past (C22)
	off        int             // own turns turned off in the host (disabled/OOC): never made
	doneSrc    []memory.Source // own made sources and inherited ones: what KNOWN reads
}

// backfillOrder applies the cold start's order and limit to the eligible
// turns (in story order); it never changes eligible.
func backfillOrder(eligible []memory.Source, max int, recentFirst bool) []memory.Source {
	asks := append([]memory.Source(nil), eligible...)
	if recentFirst {
		for i, j := 0, len(asks)-1; i < j; i, j = i+1, j-1 {
			asks[i], asks[j] = asks[j], asks[i]
		}
	}
	if max > 0 && len(asks) > max {
		asks = asks[:max]
	}
	return asks
}

// backfillSelect is the cold start's choice of turns, shared by Backfill and
// BackfillPreview so the preview shows exactly what Start would ask. It
// makes no write and no call.
func (w *Worker) backfillSelect(session string, turns []memory.ScopedTurn) (backfillSelection, error) {
	var out backfillSelection
	jobs, err := w.chatJobs(session)
	if err != nil {
		return out, err
	}
	// the read scope the worker uses: a branch's copies of parent turns are
	// the parent's and are not asked for here. The chat's own turns off in
	// the host are counted (shown, never asked) before On drops them.
	for _, t := range turns {
		if t.Off && !t.Inherited {
			out.off++
		}
	}
	var asks []memory.Source
	remake := map[string]bool{} // source keys whose calls are used up: made anew
	for _, t := range memory.On(turns) {
		if t.Inherited {
			out.inherited++
			if t.Past {
				out.past++
			}
			out.doneSrc = append(out.doneSrc, t.Source)
			continue
		}
		out.own++
		if !t.Source.Readable() {
			out.unreadable++
			continue
		}
		st := jobs.standing(t)
		switch {
		case st.State == TurnDone:
			out.made++
			out.doneSrc = append(out.doneSrc, t.Source)
		case st.remake:
			// a turn whose calls are used up (confirmed or not) is made
			// again from the start: the cold start is the one way back
			// for failed turns (1.6: no separate remake button)
			remake[t.Source.Key()] = true
			asks = append(asks, t.Source)
		case st.called && readyTurn(t, jobs.granted):
			// a turn already granted whose job is being made, waits to
			// retry or is held after a failed call is left out before the
			// order and the limit: it is on its way and must not take the
			// place of a turn never made (1.6 review defect #6). A confirmed
			// turn needs no grant to be made, so it is on its way once its
			// job was called; a confirmed turn without memories whose job
			// was never called (its reply edited after it was made: the
			// edit gives it a new source, still confirmed) is asked like a
			// turn of history (bug report 12-07: turn 39 left out).
			out.busy++
		default:
			// never called, or its grant taken back (a cancelled run)
			asks = append(asks, t.Source)
		}
	}
	out.eligible, out.remake = asks, remake
	return out, nil
}

// BackfillPlan is what Start of the cold start would ask now (1.7 라): read
// with the same choice as Backfill, with no write and no model call. Turns
// left out (made, on their way, inherited) are counted, never called
// "did not happen".
type BackfillPlan struct {
	TotalTurns     int   `json:"total_turns"`     // the chat's own turns in its read scope
	AlreadyMade    int   `json:"already_made"`    // own turns with done memories
	InProgress     int   `json:"in_progress"`     // own turns already being made or waiting to retry
	Unreadable     int   `json:"unreadable"`      // own turns whose text is not known yet
	TotalEligible  int   `json:"total_eligible"`  // turns Start may ask: never made, and calls used up
	Remake         int   `json:"remake"`          // of the selected turns: calls used up, made anew
	Turns          []int `json:"turns"`           // the turns Start would ask (after order and limit), in ask order
	FirstTurn      int   `json:"first_turn"`      // lowest selected turn (0 when none)
	LastTurn       int   `json:"last_turn"`       // highest selected turn (0 when none)
	RemainingAfter int   `json:"remaining_after"` // TotalEligible - len(Turns): left for a later run
	// InheritedPastTurns are read scope turns that are another chat's (a
	// branch's parent turns, an attached past): read, never made here.
	InheritedPastTurns int `json:"inherited_past_turns"`
	AttachedPastTurns  int `json:"attached_past_turns"` // of the inherited: an attached past (C22)
	// OffTurns are the chat's own turns turned off in the host (disabled /
	// OOC): left out of the read scope, never made, counted here only.
	OffTurns int `json:"off_turns"`
	// The estimate (참고치): selected turns' text with the instructions and a
	// growing KNOWN block, within the reading ceiling; tokens counted as one
	// per non-ASCII rune and one per four ASCII runes (over, not under, for
	// Korean). A long reply's extra parts are counted with the instructions
	// once more each.
	EstimatedInputChars  int  `json:"estimated_input_chars"`
	EstimatedInputTokens int  `json:"estimated_input_tokens"`
	Estimate             bool `json:"estimate"` // always true: an estimate, not a count
}

// knownGrowthChars is the KNOWN chars a made turn is assumed to add when the
// chat has no made turn to measure from (estimate only; never a limit).
const knownGrowthChars = 1200

func knownForRead(ctx context.Context, st Store, earlier []memory.Source, past int) (memory.Known, error) {
	if ks, ok := st.(interface {
		KnownForStoryContext(context.Context, []memory.Source, int) (memory.Known, error)
	}); ok && past > 0 && useSQLContexts(st) {
		return ks.KnownForStoryContext(ctx, earlier, past)
	}
	if ks, ok := st.(interface {
		KnownForStory([]memory.Source, int) (memory.Known, error)
	}); ok && past > 0 {
		return ks.KnownForStory(earlier, past)
	}
	if ks, ok := st.(interface {
		KnownForContext(context.Context, []memory.Source) (memory.Known, error)
	}); ok && useSQLContexts(st) {
		return ks.KnownForContext(ctx, earlier)
	}
	return st.KnownFor(earlier)
}

// BackfillPreview reads what Backfill(session, turns, max, recentFirst)
// would ask now, without granting, remaking, notifying or calling: it runs
// SELECTs only. turns is a snapshot of the chat (memory.WithPast taken under
// the observation lock); the reads here need not hold that lock.
func (w *Worker) BackfillPreview(session string, turns []memory.ScopedTurn, maxTurns int, recentFirst bool) (BackfillPlan, error) {
	var plan BackfillPlan
	sel, err := w.backfillSelect(session, turns)
	if err != nil {
		return plan, err
	}
	asks := backfillOrder(sel.eligible, maxTurns, recentFirst)
	plan = BackfillPlan{TotalTurns: sel.own, AlreadyMade: sel.made, InProgress: sel.busy, Unreadable: sel.unreadable,
		TotalEligible: len(sel.eligible), Turns: make([]int, len(asks)), RemainingAfter: len(sel.eligible) - len(asks),
		InheritedPastTurns: sel.inherited, AttachedPastTurns: sel.past, OffTurns: sel.off, Estimate: true}
	for i, src := range asks {
		plan.Turns[i] = src.Turn
		if sel.remake[src.Key()] {
			plan.Remake++
		}
		if i == 0 || src.Turn < plan.FirstTurn {
			plan.FirstTurn = src.Turn
		}
		if i == 0 || src.Turn > plan.LastTurn {
			plan.LastTurn = src.Turn
		}
	}
	if len(asks) == 0 {
		return plan, nil
	}
	// KNOWN now: every stored record the made turns hold, unfiltered (an
	// upper side of what a selection shows); it grows by the average a made
	// turn holds for each turn made before the next in this run
	base, growth := 0, knownGrowthChars
	knownProse := ""
	var current memory.Known
	var earlier []string
	if len(sel.doneSrc) > 0 {
		k, err := knownForRead(context.Background(), w.st, sel.doneSrc, sel.past)
		if err != nil {
			return plan, err
		}
		all := memory.Selection{Names: k.Names, Relations: k.Relations, Memories: k.Memories, Awareness: k.Awareness, Links: k.Links}
		base = len([]rune(memory.RenderKnown(all, memory.Superseded(k))))
		knownProse = memory.KnownProse(k)
		current = k
		for _, src := range sel.doneSrc {
			earlier = append(earlier, memory.TurnText(memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(src))))
		}
		if base > 0 {
			growth = max(base/len(sel.doneSrc), 1)
		}
	}
	assembler, err := newPromptAssembler(w.st, w.readMax())
	if err != nil {
		return plan, err
	}
	story := append([]memory.Source(nil), asks...)
	sort.Slice(story, func(i, j int) bool { return story[i].Turn < story[j].Turn })
	for k, src := range story {
		read := memory.SourceWithoutMarkup(memory.SourceWithoutReasoning(src))
		read.Turn += sel.past
		reminder := assembler.reminder(read, knownProse)
		parts := memory.ReplyParts(read)
		for i := range parts {
			text := memory.TurnText(read)
			if len(parts) > 1 {
				text = memory.PartText(read, parts, i, memory.Output{})
			}
			known := base + growth*k
			if assembler.ceiling > 0 {
				known = min(known, assembler.knownBudget(read, text, reminder))
			}
			// Future turns have no answer yet; estimate their KNOWN at one
			// token per character. All actual formatting is shared.
			_, shown, _ := assembler.selectKnown(read, current, text, earlier, reminder)
			if k > 0 {
				shown = strings.Repeat("가", max(known, 0))
			}
			chars, tokens := assembler.measure(read, shown, text, reminder)
			plan.EstimatedInputChars += chars
			plan.EstimatedInputTokens += tokens
		}
	}
	return plan, nil
}

// estimateTokens counts one token per non-ASCII rune and one per four ASCII
// runes (rounded up): over, not under, for Korean text.
func estimateTokens(s string) int {
	ascii, other := 0, 0
	for _, r := range s {
		if r < 128 {
			ascii++
		} else {
			other++
		}
	}
	return other + (ascii+3)/4
}

func addUsage(job *store.Job, r provider.Result) {
	add := func(total **int, reported *int, value int) {
		if reported == nil && value == 0 {
			return
		}
		if reported != nil {
			value = *reported
		}
		if *total != nil {
			value += **total
		}
		*total = &value
	}
	add(&job.PromptTokenDelta, r.PromptTokenCount, r.PromptTokens)
	add(&job.OutputTokenDelta, r.OutputTokenCount, r.OutputTokens)
	add(&job.CacheReadTokenDelta, r.CacheReadTokenCount, r.CacheReadTokens)
	add(&job.CacheWriteTokenDelta, r.CacheWriteTokenCount, r.CacheWriteTokens)
}
