package store

import (
	"database/sql"
	"encoding/json"
	"fmt"
	"strconv"
	"strings"

	"archivecenter2/goservice/internal/memory"
)

// InjectedMemory is a stored record at delivery time, projected as the
// memory list projects it; Secret records delivery's existing lane decision.
// It is not persisted.
type InjectedMemory struct {
	ListedMemory
	Past bool `json:"past,omitempty"`
}

type injectedTurn struct {
	turn, turnID int
	past         bool
}

func injectedPositions(scope []memory.ScopedTurn) map[string]injectedTurn {
	positions := map[string]injectedTurn{}
	ownPos := 0
	for _, t := range scope {
		if t.Past {
			if _, exists := positions[t.Source.Key()]; !exists {
				positions[t.Source.Key()] = injectedTurn{turn: t.Source.Turn, past: true}
			}
			continue
		}
		ownPos++
		info := injectedTurn{turn: ownPos, turnID: t.OwnSource().Turn}
		positions[t.Source.Key()] = info
		positions[t.OwnSource().Key()] = info
	}
	return positions
}

func projectInjectedTurn(info injectedTurn, original int) (turn, turnID int) {
	turn, turnID = original, original
	if !info.past && info.turn > 0 {
		turn = info.turn
		if info.turnID > 0 {
			turnID = info.turnID
		}
	}
	return
}

// InjectedMemories reads only the delivered IDs, preserving delivery order.
// Own positions include branch copies; attached past keeps its original turn.
func (d *DB) InjectedMemories(chat string, ids []string, scope []memory.ScopedTurn, secrets map[string]bool) ([]InjectedMemory, error) {
	out := []InjectedMemory{}
	if len(ids) == 0 {
		return out, nil
	}
	args := make([]any, 0, len(ids))
	for _, id := range ids {
		n, err := strconv.ParseInt(strings.TrimPrefix(id, "M"), 10, 64)
		if err != nil {
			return nil, fmt.Errorf("memory id: %w", err)
		}
		args = append(args, n)
	}
	in := "(" + strings.TrimSuffix(strings.Repeat("?,", len(args)), ",") + ")"
	type read struct {
		m                        memory.Memory
		turn, turnID, sourceTurn int
		inherited                bool
		past                     bool
	}
	byID := map[string]read{}
	refs := []string{}
	positions := injectedPositions(scope)
	err := d.each(`SELECT m.id, m.detail, j.session_key, j.turn_id, j.source_key
		FROM memories m JOIN gen_jobs j ON j.job_id=m.job_id WHERE m.id IN `+in, args, func(rows *sql.Rows) error {
		var id int64
		var raw, session, source string
		var turn int
		if err := rows.Scan(&id, &raw, &session, &turn, &source); err != nil {
			return err
		}
		var m memory.Memory
		if err := json.Unmarshal([]byte(raw), &m); err != nil {
			return err
		}
		info := positions[source]
		displayTurn, turnID := projectInjectedTurn(info, turn)
		byID[fmt.Sprintf("M%d", id)] = read{m: m, turn: displayTurn, turnID: turnID, sourceTurn: turn, inherited: info.past || session != chat, past: info.past}
		refs = append(refs, listedNameRefs(m)...)
		return nil
	})
	if err != nil {
		return nil, err
	}
	names, _, err := d.scopedNamesAndTypes(refs, chat, scope)
	if err != nil {
		return nil, err
	}
	name := func(id string) string {
		if n, ok := names[id]; ok {
			return n
		}
		return id
	}
	for _, id := range ids {
		r, ok := byID[id]
		if !ok {
			continue
		}
		v := listedMemory(r.m, name)
		v.EffectRefs = effectAbouts(r.m)
		v.Standing = bool(r.m.Standing)
		v.ID, v.Turn, v.Inherited, v.Secret = id, r.turn, r.inherited, secrets[id]
		v.TurnID, v.SourceTurn = r.turnID, r.sourceTurn
		out = append(out, InjectedMemory{ListedMemory: v, Past: r.past})
	}
	return out, nil
}
