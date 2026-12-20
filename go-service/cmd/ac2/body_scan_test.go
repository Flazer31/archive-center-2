package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"

	"archivecenter2/goservice/internal/ingest"
	"archivecenter2/goservice/internal/lifecycle"
	"archivecenter2/goservice/internal/memory"
	"archivecenter2/goservice/internal/observe"
	"archivecenter2/goservice/internal/store"
)

func TestBodyScanResendMissingTextMariaDB(t *testing.T) {
	f := newBodyScanFixture(t)
	bodyOn(t, f.pipe, f.db)
	const chat = "resend-scan"
	const reply = "Mina is a woman. She smiled."
	user := memRow(0, "user", "u1", "", "Continue")
	full := memRow(1, "char", "a1", "g1", reply)
	n, hash := ingest.Fingerprint(reply)
	missing := strings.Replace(full, fmt.Sprintf(`"text":%q`, reply), fmt.Sprintf(`"len":%d,"h":%q`, n, hash), 1)
	srv := observe.NewServer(store.RawSink{DB: f.db})
	srv.After = f.pipe
	post := func(seq int, row string, wantResend bool) {
		t.Helper()
		event := attEvent(seq, "output", chat, user, row)
		raw, err := json.Marshal(observe.Batch{Contract: observe.ContractVersion, Events: []json.RawMessage{event.Event}})
		if err != nil {
			t.Fatal(err)
		}
		got := callMem(t, srv.Handler().ServeHTTP, "POST", "/observe", string(raw))
		if got.Code != http.StatusOK || (got.V["resend_text"] == true) != wantResend {
			t.Fatalf("observe: %d %s", got.Code, got.Raw)
		}
	}
	var who string
	m := f.critic(t, func(w http.ResponseWriter, _ *http.Request, prompt string) {
		if who == "" || !strings.Contains(prompt, reply) {
			t.Errorf("scan lacked resent source evidence: %q", prompt)
		}
		scanCriticReply(w, fmt.Sprintf(`{"profiles":[{"who":%q,"turn":1,"sex":"female","q":"Mina is a woman."}]}`, who))
	})
	post(1, missing, true)
	scan := bodyScanHandler(f.pipe, f.db, m)
	scanResult(t, scanPOST(t, scan, chat, 200), 0, 0)
	if f.calls.Load() != 0 {
		t.Fatal("scan sent an unreadable source to the critic")
	}
	post(2, full, false)
	var scope []memory.ScopedTurn
	if err := f.pipe.WithSession("chat:"+chat, func(s *lifecycle.Session) { scope = memory.ScopeOf(s) }); err != nil {
		t.Fatal(err)
	}
	if len(scope) != 1 || len(scope[0].Source.Responses) != 1 || scope[0].Source.Responses[0].Data != reply {
		t.Fatalf("resend did not restore one complete turn: %+v", scope)
	}
	job := u3Save(t, f.db, scope[0].Source, `{"entities":[{"id":"n1","name":"Mina","type":"person","q":"Mina"}]}`)
	who = f.name(t, job.ID, "Mina")
	scanResult(t, scanPOST(t, scan, chat, 200), 1, 1, "Mina")
	if f.calls.Load() != 1 || f.count(t, "SELECT COUNT(*) FROM body_events WHERE job_id=? AND kind='profile'", job.ID) != 1 {
		t.Fatal("resend did not produce exactly one scanned profile")
	}
}

func TestBodyScanPassiveAgeChild(t *testing.T) {
	for _, tc := range []struct {
		name, text, quote string
		allow             bool
	}{
		{"English child", "Mina is six years old. She smiled.", "She smiled.", false},
		{"English child after em dash", "Mina was very young—seven years old. She smiled.", "She smiled.", false},
		{"Korean numeric child", "Mina는 7살이었다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean spelled child", "Mina는 여덟 살이었다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean spelled seven", "Mina는 일곱 살이었다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean age suffix alone", "Mina는 7세였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean full age six", "Mina는 만 6세였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean full age seven", "Mina는 만 7세 아이였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"English teen", "Mina is 16 years old and attends high school. She smiled.", "She smiled.", true},
		{"Korean teen", "Mina는 17살 여고생이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean spelled sixteen", "Mina는 열여섯 살 여고생이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean spelled seventeen", "Mina는 열일곱 살 여고생이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean spelled eighteen", "Mina는 열여덟 살이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean spelled twenty-one", "Mina는 스물한 살이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean spelled twenty-two", "Mina는 스물두 살이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean spelled thirty-five", "Mina는 서른다섯 살의 의사였다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean spaced tens", "Mina는 열 여섯 살이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"English hyphenated tens", "Mina is twenty-five years old. She smiled.", "She smiled.", true},
		{"English spaced tens", "Mina is thirty six years old. She smiled.", "She smiled.", true},
		{"Korean spelled age difference", "Mina는 그보다 두 살 연상이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean numeric age difference", "Mina는 3살 차이 언니가 있다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean heir generation", "Mina는 재벌 3세 상속녀다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean immigrant generation", "Mina는 이민 2세였다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean century", "Mina는 3세기에 지어진 탑을 봤다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean generation suffix", "Mina는 2세대 대표였다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean set suffix", "Mina는 3세트를 이겼다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean royal title", "Mina는 루이 4세 초상화를 봤다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean age after a century", "Mina는 3세기 기록에 따르면 만 6세였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"mother with child", "엄마인 Mina는 7살 아이를 돌봤다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"mother caring for a child", "엄마인 Mina는 어린애를 돌봤다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver with 짜리", "엄마인 Mina는 7살짜리 아이를 돌봤다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver with 난", "엄마인 Mina는 일곱 살 난 아이를 돌봤다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver with 된", "엄마인 Mina는 7살 된 아이를 안았다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver with 배기", "엄마인 Mina는 일곱 살배기 아이를 키웠다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver holding a daughter", "엄마인 Mina는 7살 딸아이를 안았다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver living with a child", "엄마인 Mina는 7살인 아이와 함께 살았다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"English caregiver holding a newborn baby", "Mina held her newborn baby. She smiled.", "She smiled.", true},
		{"English caregiver with repeated baby mention", "Mina held her baby, and the baby cried. She smiled.", "She smiled.", true},
		{"English caregiver giving birth to a first child", "Mina gave birth to her first child. She smiled.", "She smiled.", true},
		{"English caregiver giving birth with one modifier", "Mina gave birth to a little girl. She smiled.", "She smiled.", true},
		{"English caregiver giving birth with two modifiers", "Mina gave birth to a healthy little girl. She smiled.", "She smiled.", true},
		{"Korean caregiver with repeated baby mention", "Mina는 아기를 안았고, 아기는 울었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver going to daycare", "엄마인 Mina는 아이를 안고 어린이집으로 향했다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver pushing a stroller", "엄마인 Mina는 아기를 안고 유아차를 밀었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean caregiver visiting a children's clothing store", "엄마인 Mina는 아이를 안고 아동복 매장에 갔다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean daycare pupil", "Mina는 어린이집 원생이었다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean daycare attendee", "Mina는 어린이집에 다녔다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean child seated in a stroller", "Mina는 유아차에 앉아 있었다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean child wearing children's clothes", "Mina는 아동복을 입었다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young lead not directly after comparative", "누구보다 씩씩한 Mina는 겨우 일곱 살 어렸지만 용감했다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"English possessive baby with two modifiers", "Mina was her healthy little baby. She smiled.", "She smiled.", false},
		{"Korean young child noun", "Mina는 7살 어린애였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young age", "Mina는 일곱 살 어린 나이였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young princess", "Mina는 일곱 살 어린 공주였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean comparison in prior sentence", "Mina는 나보다 키가 컸다. 일곱 살 어린 나이였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young age after comparison", "Mina는 언니보다 작은 일곱 살 어린 나이였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young girl after comparison", "Mina는 또래보다 작은 일곱 살 어린 여자아이였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean child noun beginning with 어리", "Mina는 또래보다 작은 7살 어리광쟁이였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"English numeric child", "Mina is 6 years old. She smiled.", "She smiled.", false},
		{"English hyphenated numeric child", "Mina is a 7-year-old. She smiled.", "She smiled.", false},
		{"Korean numeric older generation suffix", "Mina는 남편보다 3세 연상이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean older with particle", "Mina는 동생보다 두 살이 많았다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean older with emphasis particle", "Mina는 세 살이나 많은 언니다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean older conjugated", "Mina는 그보다 두 살 많았다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger sibling comparison", "Mina는 그보다 두 살 어린 동생이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger sibling without comparison marker", "Mina에게는 두 살 어린 동생이 있다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger sister without comparison marker", "Mina는 Jin의 두 살 어린 여동생이다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger partner comparison", "Mina는 그보다 두 살 어린 애인이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger conjugated", "Mina는 그보다 두 살 어렸다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger conjugated without comparison marker", "Jin은 스무 살이었다. Mina는 두 살 어렸다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger generation suffix", "Mina는 남편보다 3세 어렸다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger contrastive comparison", "Mina는 두 살 어렸지만 언니 같았다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean explicit younger comparison with 겨우 and contrast", "Mina는 그보다 겨우 두 살 어렸지만 언니 같았다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean explicit younger comparison with 겨우", "Mina는 그보다 겨우 두 살 어렸다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger partner with 한테", "Mina는 두 살 어린 애인한테 반했다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean young age in a past time clause", "Mina는 겨우 일곱 살 어렸을 때였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"English non-breaking hyphen tens", "Mina is twenty‑one years old. She smiled.", "She smiled.", true},
		{"English yo-yo", "Mina had one yo-yo. She smiled.", "She smiled.", true},
		{"Korean aged subject playing with a child", "7살인 Mina는 어린애와 함께 놀았다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean aged subject holding a baby", "일곱 살 Mina는 아기를 안았다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young child copula 인데", "Mina는 겨우 일곱 살 어린 애인데 혼자 학교에 갔다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young child copula 인 줄", "Mina는 일곱 살 어린 애인 줄 알았다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young child copula 인걸", "Mina는 아직 일곱 살 어린 애인걸. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean young connective without comparison", "Mina는 일곱 살 어리고 순진한 아이였다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"mother feeding a girl", "엄마인 Mina는 여자아이에게 밥을 먹였다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"mother feeding an aged girl", "엄마인 Mina는 7살 여자아이에게 밥을 먹였다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger conditional comparison", "Mina는 그보다 두 살 어리면 괜찮다고 했다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger exclamative comparison", "Mina는 그보다 두 살 어리잖아. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean younger student comparison", "Mina는 그보다 두 살 어린 학생이었다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean teen described as a girl", "여고생인 Mina는 활발한 여자아이였다. 그녀는 웃었다.", "그녀는 웃었다.", true},
		{"Korean elementary schooler holding a baby", "초등학생인 Mina는 아기를 안았다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean kid playing with a child", "꼬마 Mina는 어린애와 함께 놀았다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"English appositive child holding a baby", "Mina, a child, held her baby. She smiled.", "She smiled.", false},
		{"English appositive toddler with baby blanket", "Mina, a toddler, clutched her baby blanket. She smiled.", "She smiled.", false},
		{"English little girl holding a baby brother", "Mina was a little girl holding her baby brother. She smiled.", "She smiled.", false},
		{"Korean young lover copula guess", "Mina는 일곱 살 어린 애인거 같았다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"Korean merely young past tense", "Mina는 겨우 일곱 살 어렸지만 용감했다. 그녀는 웃었다.", "그녀는 웃었다.", false},
		{"English caregiver toddler repeated", "Mina held her toddler, and the toddler cried. She smiled.", "She smiled.", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan := store.BodyScanPlan{
				People: []store.BodyScanPerson{{Who: "N1", Aliases: map[string]string{"N1": "Mina"}}},
				Turns:  []store.BodyScanTurn{{Number: 1, JobID: 11, Text: []string{tc.text}}},
			}
			batches, _ := bodyScanBatches(plan)
			if len(batches) != 1 || len(batches[0]) != 1 || len(batches[0][0].Excerpts) == 0 {
				t.Fatalf("missing source evidence: %+v", batches)
			}
			rows, err := parseBodyScan(fmt.Sprintf(`{"profiles":[{"who":"N1","turn":1,"sex":"female","q":%q}]}`, tc.quote), batches[0])
			if err != nil || (len(rows) == 1) != tc.allow {
				t.Fatalf("rows=%+v err=%v, allow=%t", rows, err, tc.allow)
			}
		})
	}
}
