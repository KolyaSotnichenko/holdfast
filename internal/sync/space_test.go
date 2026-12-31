package sync

import (
	"crypto/ed25519"
	"encoding/binary"
	"testing"
	"time"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/store"
)

type nothing struct{}

func (nothing) Send(net.NodeID, net.Protocol, []byte)           {}
func (nothing) Now() time.Time                                  { return time.Time{} }
func (nothing) After(time.Duration, func())                     {}
func (nothing) Commit(store.Batch, func(error))                 {}
func (nothing) Get(core.ID, core.ID) ([]byte, bool)             { return nil, false }
func (nothing) Load() ([]store.Record, []core.ID, error)        { return nil, nil, nil }
func (nothing) Admit(*Space, *core.Op) net.Code                 { return "" }
func (nothing) Room(*Space, net.NodeID, *core.Op, int) net.Code { return "" }
func (nothing) Accepted(*Space, *core.Op, net.NodeID)           {}
func (nothing) Rejected(*Space, core.ID, net.NodeID, error)     {}
func (nothing) Durable(*Space, core.ID)                         {}

// T-NET-5 (NET-6): незнайомців може бути скільки завгодно, а пам'ятаємо небагатьох.
// Голови хоста пулу лишаються.
func TestNET5StrangersDoNotFillMemory(t *testing.T) {
	owner := ed25519.NewKeyFromSeed(make([]byte, 32))
	hostKey := ed25519.NewKeyFromSeed([]byte("hosthosthosthosthosthosthosthost"))
	host := core.PublicKeyOf(hostKey)
	genesis, err := core.Sign(owner, core.Body{Kind: core.KindGenesis,
		Payload: core.Manifest{Owner: core.PublicKeyOf(owner), R: 1, W: 1}.Encode()})
	if err != nil {
		t.Fatal(err)
	}
	id := genesis.ID()
	grant, err := core.SignGrant(hostKey, core.GrantTerms{Space: id})
	if err != nil {
		t.Fatal(err)
	}
	pool, err := core.Sign(owner, core.Body{Space: id, Parents: []core.ID{id}, Kind: core.KindHosts,
		Payload: core.EncodeHosts([]*core.Grant{grant})})
	if err != nil {
		t.Fatal(err)
	}
	n := nothing{}
	env := Env{Net: n, Clock: n, Store: n}
	s := NewSpace(id, DefaultConfig, env, NewCommitter(n, nil), n)
	for _, op := range []*core.Op{genesis, pool} {
		if err := s.Append(host, op); err != nil {
			t.Fatal(err)
		}
	}
	s.HandleHeads(host, &net.Heads{Space: id, Heads: []core.ID{pool.ID()}}, true)
	for i := range uint32(1000) {
		var stranger net.NodeID
		binary.BigEndian.PutUint32(stranger[:], i)
		s.HandleHeads(stranger, &net.Heads{Space: id, Heads: make([]core.ID, 100)}, true)
	}
	if len(s.claims) > maxClaims {
		t.Errorf("remembers heads of %d nodes, limit %d", len(s.claims), maxClaims)
	}
	if len(s.Claimed(host)) != 2 {
		t.Error("a host of the pool was forgotten")
	}
}
