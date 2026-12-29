package replica

import (
	"bytes"
	"crypto/sha256"
	"encoding/binary"
	"io"
	"slices"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
	"github.com/KolyaSotnichenko/holdfast/internal/sync"
)

// digest це відповідь аудиту для однієї операції (REP-8).
func digest(nonce [32]byte, raw []byte) core.ID {
	return sha256.Sum256(append(slices.Clone(nonce[:]), raw...))
}

func newNonce(r io.Reader) (n [32]byte) {
	if _, err := io.ReadFull(r, n[:]); err != nil {
		panic("replica: no randomness: " + err.Error()) // без випадковості працювати не можна
	}
	return n
}

// proves каже, чи доводить відповідь, що хост має всі операції ids.
func proves(g *core.Graph, nonce [32]byte, ids []core.ID, m *net.Proof) bool {
	if len(m.Digests) != len(ids) {
		return false
	}
	for i, id := range ids {
		if op := g.Get(id); op == nil || m.Digests[i] != digest(nonce, op.Encode()) {
			return false
		}
	}
	return true
}

// audit це перевірка одного хоста, яка ще триває.
type audit struct {
	at            hostSpace
	ids           []core.ID
	nonce         [32]byte
	answered      bool
	wrong, silent int
}

// auditor веде вибіркові аудити (REP-8a). Спільний для хоста й клієнта.
type auditor struct {
	cfg  *Config
	env  sync.Env
	view *view
	obs  Observer
	open []*audit
}

// start починає аудит на випадковій вибірці з ids.
func (a *auditor) start(host net.NodeID, space core.ID, ids []core.ID) {
	at := hostSpace{host, space}
	if len(ids) == 0 || slices.ContainsFunc(a.open, func(x *audit) bool { return x.at == at }) {
		return
	}
	ids = slices.Clone(ids)
	n := min(len(ids), a.cfg.AuditSample)
	for i := range n { // перші n кроків перемішування Фішера — Єйтса
		var b [8]byte
		if _, err := io.ReadFull(a.env.Rand, b[:]); err != nil {
			panic("replica: no randomness: " + err.Error())
		}
		j := i + int(binary.LittleEndian.Uint64(b[:])%uint64(len(ids)-i))
		ids[i], ids[j] = ids[j], ids[i]
	}
	x := &audit{at: at, ids: ids[:n]}
	a.open = append(a.open, x)
	a.ask(x)
}

func (a *auditor) ask(x *audit) {
	if x.answered || x.nonce == [32]byte{} {
		x.nonce, x.answered = newNonce(a.env.Rand), false
	}
	// Повтор без відповіді має той самий nonce, щоб запізніла відповідь теж
	// рахувалася.
	a.env.Send(x.at.host, &net.Challenge{Space: x.at.space, Nonce: x.nonce, IDs: x.ids})
}

// tick повторює аудити, на які немає правильної відповіді. Викликається з кожним
// heartbeat.
func (a *auditor) tick() {
	for _, x := range slices.Clone(a.open) {
		if a.view.status(x.at.host) != Alive {
			a.close(x) // про мертвий хост дбає REP-3
			continue
		}
		if !x.answered {
			x.silent++
		}
		if x.wrong >= a.cfg.AuditWrong || x.silent >= a.cfg.AuditSilent {
			a.close(x)
			if !a.view.unreliable[x.at] {
				a.view.unreliable[x.at] = true
				a.obs(Event{Kind: EventUnreliable, Space: x.at.space, Node: x.at.host})
			}
			continue
		}
		a.ask(x)
	}
}

func (a *auditor) close(x *audit) {
	a.open = slices.DeleteFunc(a.open, func(y *audit) bool { return x == y })
}

// proof обробляє відповідь.
func (a *auditor) proof(from net.NodeID, g *core.Graph, m *net.Proof) {
	for _, x := range a.open {
		if x.at != (hostSpace{from, m.Space}) || !bytes.Equal(x.nonce[:], m.Nonce[:]) || x.answered {
			continue
		}
		x.answered = true
		if !proves(g, x.nonce, x.ids, m) {
			x.wrong++
			return
		}
		a.close(x)
		if a.view.unreliable[x.at] {
			delete(a.view.unreliable, x.at)
			a.obs(Event{Kind: EventReliable, Space: m.Space, Node: from})
		}
		return
	}
}
