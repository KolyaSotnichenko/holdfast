package replica

import (
	"crypto/ed25519"

	"github.com/KolyaSotnichenko/holdfast/internal/core"
)

// MaxJoins: стільки прохань на одне запрошення хост приймає від клієнтів (HOST-6c).
const MaxJoins = 1000

// mine каже, чи цю операцію створив саме цей користувач. Прохання підписано ключем
// запрошення, тому його впізнаємо за вмістом.
func (c *Client) mine(op *core.Op) bool {
	if c.author == nil {
		return false
	}
	self := core.PublicKeyOf(c.author)
	r, ok := op.Join()
	return op.Author() == self || ok && r.Key == self
}

// Invite повертає ключ чинного запрошення до простору, а якщо такого немає, створює
// його (ACL-9).
func (c *Client) Invite(id core.ID) (ed25519.PrivateKey, error) {
	sp := c.spaces[id]
	if sp == nil || sp.Graph() == nil {
		return nil, ErrUnknownSpace
	}
	for n := uint32(0); ; n++ {
		key := core.InviteKey(c.author, id, n)
		guest := core.PublicKeyOf(key)
		if sp.Graph().Revoked(guest) {
			continue
		}
		if sp.Graph().Role(guest) == core.RoleGuest {
			return key, nil
		}
		_, err := c.Append(id, core.KindACL, core.ACLChange{Key: guest, Role: core.RoleGuest}.Encode())
		return key, err
	}
}

// Ask просить доступ для користувача за запрошенням (ACL-10). Якщо прохання вже чекає
// на відповідь, нового не створює.
func (c *Client) Ask(id core.ID, guest ed25519.PrivateKey, name string) error {
	return c.AskFor(id, guest, core.JoinRequest{Key: core.PublicKeyOf(c.author), Name: name})
}

// AskFor це Ask для довільного ключа.
func (c *Client) AskFor(id core.ID, guest ed25519.PrivateKey, r core.JoinRequest) error {
	sp := c.spaces[id]
	if sp == nil || sp.Graph() == nil {
		return ErrUnknownSpace
	}
	g := sp.Graph()
	if g.Joins(core.PublicKeyOf(guest)) > 0 {
		for _, old := range g.Requests(g.Effective()) {
			// У приватному просторі ім'я зашифровано щоразу інакше, тож дивимося лише на ключ.
			if old.Key == r.Key && (old.Name == r.Name || g.Manifest().Private) {
				return nil
			}
		}
	}
	if v := c.keys(sp); v != nil {
		boxes, err := v.SealName(r.Key, r.Name)
		if err != nil {
			return err
		}
		r.Name, r.Boxes = "", boxes
	}
	_, err := c.appendBy(guest, sp, core.KindJoin, r.Encode())
	return err
}
