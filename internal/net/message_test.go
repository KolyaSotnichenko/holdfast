package net

import (
	"bytes"
	"reflect"
	"testing"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

func samples() []Message {
	ids := []core.ID{{1}, {2}}
	state := HostState{Leaves: [][]byte{{1, 2}}, Full: ids}
	return []Message{
		&Ping{state}, &Pong{},
		&Heads{Space: core.ID{3}, Heads: ids, Invite: true},
		&Heads{Reply: true},
		&Pull{Space: core.ID{3}, Seq: 1 << 40, Have: ids},
		&Ops{Space: core.ID{3}, Seq: 7, Receipts: true, Ops: [][]byte{{1}, bytes.Repeat([]byte{2}, 300)}},
		&Receipt{Raw: []byte{9}},
		&Refuse{Space: core.ID{3}, Op: core.ID{4}, Code: CodeQuota},
		&Challenge{Space: core.ID{3}, Nonce: [32]byte{5}, IDs: ids, Hold: true},
		&Proof{Space: core.ID{3}, Nonce: [32]byte{5}, Digests: ids, Promise: true},
		&Ask{Owner: core.PublicKey{6}}, &Offer{Grant: []byte{7}},
		&AskVia{Host: NodeID{8}, Owner: core.PublicKey{6}}, &OfferVia{Host: NodeID{8}, Owner: core.PublicKey{6}, Grant: []byte{7}},
	}
}

func TestMessagesRoundTrip(t *testing.T) {
	for _, m := range samples() {
		got, err := Decode(Encode(m))
		if err != nil || !reflect.DeepEqual(got, m) {
			t.Errorf("%s: got %+v, %v, want %+v", m.Name(), got, err, m)
		}
		if p := ProtocolOf(Encode(m)); p != m.Protocol() {
			t.Errorf("%s: ProtocolOf = %q, want %q", m.Name(), p, m.Protocol())
		}
	}
}

// Довільні байти не мають ламати вузол, а прийняте повідомлення має єдине
// кодування.
func FuzzDecode(f *testing.F) {
	for _, m := range samples() {
		f.Add(Encode(m))
	}
	f.Fuzz(func(t *testing.T, raw []byte) {
		if m, err := Decode(raw); err == nil && !bytes.Equal(Encode(m), raw) {
			t.Errorf("%x decodes but encodes to %x", raw, Encode(m))
		}
	})
}
