package link

import (
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

func TestCodesRoundTrip(t *testing.T) {
	space := core.ID{1, 2}
	addrs := []string{"/ip4/1.2.3.4/udp/1/quic-v1/p2p/x"}
	link := EncodeSpace(space, addrs)
	if id, got, err := DecodeSpace(" " + link + "\n"); err != nil || id != space || !slices.Equal(got, addrs) {
		t.Errorf("DecodeSpace = %s, %v, %v", id, got, err)
	}
	for _, bad := range []string{"", "hfspace1.", "hfspace1.!!", link[:len(link)-3], link + "AAAA", "hfgrant1." + link[9:]} {
		if _, _, err := DecodeSpace(bad); err == nil {
			t.Errorf("DecodeSpace accepts %q", bad)
		}
	}
	if _, _, err := DecodeGrant(encodeCode(prefixGrant, []byte("junk"), nil)); err == nil {
		t.Error("DecodeGrant accepts junk")
	}
}

// NET-5: коли адрес забагато, браузер і сервер однаково мають знайти свою.
func TestPickKeepsEveryKind(t *testing.T) {
	addrs := []string{
		"/ip4/127.0.0.1/udp/1/quic-v1", "/ip4/10.0.0.2/udp/1/quic-v1", "/ip4/1.2.3.4/udp/1/quic-v1",
		"/ip4/1.2.3.4/tcp/1", "/ip6/2001:db8::1/udp/1/quic-v1", "/ip4/192.168.0.2/udp/1/webrtc-direct/certhash/u",
	}
	text := func(a string) string { return a }
	if got, want := Pick(addrs, text, 3), []string{addrs[2], addrs[5], addrs[3]}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if got := Pick(addrs, text, 100); len(got) != 5 || slices.Contains(got, addrs[0]) {
		t.Errorf("got %v, want everything but loopback", got)
	}
	if got := Pick(addrs[:1], text, 100); len(got) != 1 {
		t.Errorf("got %v, want the only address", got)
	}
}

// OPS-5a: запрошення повертається тим самим, а зіпсоване відхиляється.
func TestInviteRoundTrip(t *testing.T) {
	want := Invite{Space: core.ID{1}, Seed: [32]byte{2}, Addrs: [][]byte{{3, 4}, {5}}}
	code := want.Encode()
	got, err := DecodeInvite(" " + code + "\n")
	if err != nil || !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, %v", got, err)
	}
	if !IsInvite(code) || IsInvite(EncodeSpace(core.ID{1}, nil)) {
		t.Error("IsInvite confuses the kinds of links")
	}
	many := Invite{Addrs: make([][]byte, MaxInviteAddrs+1)}
	for _, bad := range []string{"", EncodeSpace(core.ID{1}, nil), code[:len(code)-2], code + "AA", many.Encode()} {
		if _, err := DecodeInvite(bad); !errors.Is(err, ErrBadCode) {
			t.Errorf("%q: got %v, want ErrBadCode", bad, err)
		}
	}
}
