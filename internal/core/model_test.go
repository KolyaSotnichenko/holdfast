package core

// model це повільне й буквальне прочитання OP-5, OP-6, ACL-2, ACL-3 та ACL-3a. Тести
// властивостей порівнюють із ним Graph.
type model struct {
	ops   map[ID]*Op
	valid map[ID]bool
	owner PublicKey
}

// newModel приймає ops, у яких батьки стоять перед дітьми.
func newModel(genesis *Op, ops []*Op) *model {
	m := &model{map[ID]*Op{genesis.ID(): genesis}, map[ID]bool{genesis.ID(): true}, genesis.Author()}
	for _, op := range ops {
		m.ops[op.ID()] = op
		if m.allowed(op) {
			m.valid[op.ID()] = true
		}
	}
	return m
}

func (m *model) ancestors(op *Op) map[ID]bool {
	set := map[ID]bool{}
	var walk func(*Op)
	walk = func(o *Op) {
		for _, p := range o.body.Parents {
			if !set[p] {
				set[p] = true
				walk(m.ops[p])
			}
		}
	}
	walk(op)
	return set
}

func (m *model) allowed(op *Op) bool {
	before := m.ancestors(op)
	for id := range before {
		if !m.valid[id] {
			return false
		}
	}
	author := m.role(before, op.Author())
	switch op.Kind() {
	case KindData:
		return author == RoleOwner || author == RoleAdmin || author == RoleWriter
	case KindACL:
		target := m.role(before, op.acl.Key)
		if target == RoleOwner {
			return false
		}
		return author == RoleOwner || author == RoleAdmin && target != RoleAdmin && op.acl.Role != RoleAdmin
	}
	return false
}

// order щоразу бере найменший ID, всі батьки якого вже розставлені.
func (m *model) order(set map[ID]bool) []ID {
	placed := map[ID]bool{}
	var out []ID
	for len(out) < len(set) {
		var best *ID
		for id := range set {
			ready := !placed[id]
			for _, p := range m.ops[id].body.Parents {
				ready = ready && placed[p]
			}
			if ready && (best == nil || id.Compare(*best) < 0) {
				best = &id
			}
		}
		placed[*best] = true
		out = append(out, *best)
	}
	return out
}

// role читає ACL-3a: спершу дивимося лише на операції власника.
func (m *model) role(set map[ID]bool, key PublicKey) Role {
	if key == m.owner {
		return RoleOwner
	}
	byOwner, notAdminGrant := map[ID]bool{}, map[ID]bool{}
	for id := range set {
		op := m.ops[id]
		byOwner[id] = op.acl != nil && op.author == m.owner
		notAdminGrant[id] = op.acl != nil && op.acl.Role != RoleAdmin
	}
	if m.replay(set, byOwner, key) == RoleAdmin {
		return RoleAdmin
	}
	return m.replay(set, notAdminGrant, key)
}

// replay застосовує операції counted у канонічному порядку set. Видачу
// пропускаємо, якщо серед них є паралельне відкликання для того самого ключа.
func (m *model) replay(set, counted map[ID]bool, key PublicKey) Role {
	concurrentRevoke := func(grant ID) bool {
		for id := range set {
			c := m.ops[id].acl
			if counted[id] && c.Revoke && c.Key == key &&
				!m.ancestors(m.ops[id])[grant] && !m.ancestors(m.ops[grant])[id] {
				return true
			}
		}
		return false
	}
	role := RoleNone
	for _, id := range m.order(set) {
		c := m.ops[id].acl
		switch {
		case !counted[id] || c.Key != key:
		case c.Revoke:
			role = RoleNone
		case !concurrentRevoke(id):
			role = c.Role
		}
	}
	return role
}
