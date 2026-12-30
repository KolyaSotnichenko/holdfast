package replica

import (
	"bytes"
	"crypto/ed25519"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// T-STORE-3 (STORE-3): налаштування хоста не міняються після запису й читання, а
// про кожну зміну Consents повідомляє.
func TestSTORE3ConsentsRoundTrip(t *testing.T) {
	key := ed25519.NewKeyFromSeed(make([]byte, 32))
	now := time.Unix(1_900_000_000, 0)
	grant := func(terms core.GrantTerms) *core.Grant {
		g, err := core.SignGrant(key, terms)
		if err != nil {
			t.Fatal(err)
		}
		return g
	}
	c := NewConsents()
	saves := 0
	c.OnChange = func() { saves++ }
	kept := grant(core.GrantTerms{Space: core.ID{1}, Quota: 10})
	left := grant(core.GrantTerms{Owner: core.PublicKey{2}, Quota: 20, Expires: 2_000_000_000})
	c.Give(kept)
	c.Give(left)
	c.withdraw(key, left, now)
	c.markFull(kept, core.ID{1})
	c.setBlocked(core.ID{3}, true)
	c.setBanned(core.PublicKey{4}, true)
	if saves != 6 {
		t.Errorf("%d notifications for 6 changes", saves)
	}
	c.withdraw(key, left, now.Add(time.Hour))
	c.markFull(kept, core.ID{1})
	if saves != 6 {
		t.Error("notified without a change")
	}

	raw := c.Encode()
	got, err := DecodeConsents(raw)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got.Encode(), raw) {
		t.Error("encoding changed after a round trip")
	}
	switch {
	case !got.Allows(core.ID{1}, core.PublicKey{}, now):
		t.Error("grant is lost")
	case got.Allows(core.ID{9}, core.PublicKey{2}, now):
		t.Error("withdrawn grant works again")
	case !got.endedAt(core.ID{9}, core.PublicKey{2}).Equal(now):
		t.Error("time of the withdrawal is lost")
	case len(got.leaveList()) != 1 || len(got.fullList()) != 1:
		t.Error("leaves or full spaces are lost")
	case !got.isBlocked(core.ID{3}, core.PublicKey{}) || !got.isBlocked(core.ID{}, core.PublicKey{4}):
		t.Error("blocks are lost")
	}
	if _, err := DecodeConsents(raw[:len(raw)-1]); err == nil {
		t.Error("truncated file is accepted")
	}
}
