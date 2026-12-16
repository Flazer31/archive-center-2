package ingest

import (
	"encoding/json"
	"reflect"
	"testing"
)

func TestWave4ARawEventFields(t *testing.T) {
	for _, tc := range []struct {
		raw        string
		boot, hook string
		seq        int64
		nullable   bool
		chats      []string
	}{
		{`{"boot_id":"b","seq":0,"hook":"output","event_chat":{"chat_id":"A"},"reread_chat":{"chat_id":"B"}}`, "b", "output", 0, false, []string{"A", "B"}},
		{`{"boot_id":"b","boot_id":null,"seq":12,"seq":null,"hook":"load","stored_chat":{"rows":[]}}`, "", "load", 0, true, []string{""}},
		{`{"boot_id":"kept","seq":23,"hook":"load","stored_chat":{"rows":"invalid"}}`, "kept", "load", 23, false, nil},
		{`{"boot_id":"b","seq":99,"hook":"output","event_chat":{"chat_id":"A"},"reread_chat":{"chat_id":"A"}}`, "b", "output", 99, false, []string{"A"}},
	} {
		raw := json.RawMessage(tc.raw)
		boot, seq, hook, chats := RawEventFields(raw)
		if tc.nullable {
			if boot != nil || seq != nil {
				t.Fatalf("%s: null header decoded as %v %v", tc.raw, boot, seq)
			}
		} else if boot == nil || *boot != tc.boot || seq == nil || *seq != tc.seq {
			t.Fatalf("%s: wrong raw header", tc.raw)
		}
		if hook != tc.hook || !reflect.DeepEqual(chats, tc.chats) || !reflect.DeepEqual(chats, ChatsOf(raw)) {
			t.Fatalf("%s: got hook %q, chats %v", tc.raw, hook, chats)
		}
	}
	// Applied progress historically retains the last non-null scalar.
	raw := json.RawMessage(`{"boot_id":"b","boot_id":null,"seq":12,"seq":null,"hook":"load","stored_chat":{"rows":[]}}`)
	snapshots, boot, seq, err := FromEventWithProgress(raw, nil)
	if err != nil || len(snapshots) != 1 || boot != "b" || seq != 12 {
		t.Fatalf("applied progress: %q / %d, %d snapshots, err %v", boot, seq, len(snapshots), err)
	}
}
