package replica

import (
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
	"github.com/KolyaSotnichenko/holdfast/internal/net"
)

var (
	// ErrFewHosts: хостів менше, ніж квитанцій потрібно для «збережено».
	ErrFewHosts = errors.New("replica: not enough hosts")
	// ErrForeignGrant: хост дав згоду комусь іншому.
	ErrForeignGrant = errors.New("replica: grant is not for your key")
)

// CreateSpace створює простір разом із правилами й пулом. Згоди мають бути для
// власника: SpaceID до створення ніхто не знає. module це правила застосунку, порожній
// означає без правил.
func (c *Client) CreateSpace(m core.Manifest, module []byte, grants []*core.Grant) (id core.ID, err error) {
	if m.Private && m.Open {
		return id, ErrOpenPrivate
	}
	if err := checkPool(len(grants), m.W); err != nil {
		return id, err
	}
	for _, g := range grants {
		if g.Owner != core.PublicKeyOf(c.author) {
			return id, fmt.Errorf("%w %s: host %s", ErrForeignGrant, core.PublicKeyOf(c.author), g.Host())
		}
	}
	if len(module) > 0 {
		// Перевіряємо до створення: простір, чий перший модуль не працює, марний.
		if c.env.Rules == nil {
			return id, core.ErrBadRules
		}
		if err := c.env.Rules.Check(module); err != nil {
			return id, err
		}
		rules := core.RulesID(module)
		m.Rules = &rules
	}
	if _, err := io.ReadFull(c.env.Rand, m.Nonce[:]); err != nil {
		return id, err
	}
	op, err := c.Create(m)
	if err != nil {
		return id, err
	}
	if len(module) > 0 {
		if _, err := c.Append(op.ID(), core.KindRules, core.EncodeRules(module)); err != nil {
			return id, err
		}
	}
	if _, err = c.SetHosts(op.ID(), grants); err != nil {
		return op.ID(), err
	}
	return op.ID(), c.shareKeys(c.spaces[op.ID()])
}

func checkPool(hosts int, w uint64) error {
	if uint64(hosts) < w || hosts > core.MaxPool {
		return fmt.Errorf("%w: got %d, need from %d to %d", ErrFewHosts, hosts, w, core.MaxPool)
	}
	return nil
}

// AddHosts додає хости до чинного пулу. Нова згода хоста, який уже є в пулі, замінює
// стару.
func (c *Client) AddHosts(space core.ID, added []*core.Grant) error {
	return c.changePool(space, func(pool []*core.Grant) []*core.Grant {
		pool = slices.DeleteFunc(pool, func(g *core.Grant) bool {
			return slices.ContainsFunc(added, func(a *core.Grant) bool { return a.Host() == g.Host() })
		})
		return append(pool, added...)
	})
}

// DropHost прибирає хост із пулу.
func (c *Client) DropHost(space core.ID, host net.NodeID) error {
	return c.changePool(space, func(pool []*core.Grant) []*core.Grant {
		return slices.DeleteFunc(pool, func(g *core.Grant) bool { return g.Host() == host })
	})
}

func (c *Client) changePool(space core.ID, change func([]*core.Grant) []*core.Grant) error {
	sp := c.Space(space)
	if sp == nil || sp.Graph() == nil {
		return ErrUnknownSpace
	}
	pool := change(sp.Graph().Pool())
	if err := checkPool(len(pool), sp.Graph().Manifest().W); err != nil {
		return err
	}
	_, err := c.SetHosts(space, pool)
	return err
}
