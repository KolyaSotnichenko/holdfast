package core

// model це повільне й буквальне прочитання OP-5, OP-6, OP-9 та розділу 6. Тести
// властивостей порівнюють із ним Graph.
type model struct {
	ops   map[ID]*Op
	valid map[ID]bool
	owner PublicKey
	open  bool
}

// newModel приймає ops, у яких батьки стоять перед дітьми.
func newModel(genesis *Op, ops []*Op) *model {
	m := &model{map[ID]*Op{genesis.ID(): genesis}, map[ID]bool{genesis.ID(): true}, genesis.Author(), genesis.manifest.Open}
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

// concurrent каже, що жодна з двох операцій не є предком іншої.
func (m *model) concurrent(a, b ID) bool {
	return a != b && !m.ancestors(m.ops[a])[b] && !m.ancestors(m.ops[b])[a]
}

// activeACL повертає acl-операції, чинні в set (ACL-6, пункти 1 і 2).
func (m *model) activeACL(set map[ID]bool) map[ID]bool {
	active := map[ID]bool{}
	for id := range set {
		op := m.ops[id]
		if op.acl == nil {
			continue
		}
		active[id] = true
		for other := range set {
			r := m.ops[other]
			if op.author != m.owner && r.author == m.owner && r.acl != nil && r.acl.Revoke &&
				r.acl.Key == op.author && m.concurrent(id, other) {
				active[id] = false
			}
		}
	}
	return active
}

// mayWrite каже, чи може key писати дані після операцій set, з яких діють лише
// active.
func (m *model) mayWrite(set, active map[ID]bool, key PublicKey) bool {
	role := m.roleOf(set, active, key)
	revoked := false
	for id := range set {
		revoked = revoked || active[id] && m.ops[id].acl.Revoke && m.ops[id].acl.Key == key
	}
	if m.open && (role != RoleNone || !revoked) {
		return true
	}
	return role == RoleOwner || role == RoleAdmin || role == RoleWriter
}

func (m *model) allowed(op *Op) bool {
	before := m.ancestors(op)
	for id := range before {
		if !m.valid[id] {
			return false
		}
	}
	switch op.Kind() {
	case KindJoin:
		return m.role(before, op.author) == RoleGuest
	case KindData:
		return m.mayWrite(before, m.activeACL(before), op.author)
	case KindACL:
		author, target := m.role(before, op.author), m.role(before, op.acl.Key)
		if target == RoleOwner {
			return false
		}
		if target == RoleAdmin && op.acl.Role == RoleWriter {
			return false
		}
		if op.acl.Role == RoleGuest && target != RoleNone && target != RoleGuest {
			return false
		}
		return author == RoleOwner || author == RoleAdmin && target != RoleAdmin && op.acl.Role != RoleAdmin
	}
	return false
}

// effective читає ACL-6 для множини всіх валідних операцій.
func (m *model) effective(id ID) bool {
	op, active := m.ops[id], m.activeACL(m.valid)
	if op.author == m.owner {
		return true
	}
	if op.acl != nil {
		return active[id]
	}
	before := m.ancestors(op)
	if op.join != nil {
		if m.roleOf(before, active, op.author) != RoleGuest {
			return false
		}
	} else if !m.mayWrite(before, active, op.author) {
		return false
	}
	wasAdmin := m.roleOf(before, active, op.author) == RoleAdmin
	for r, on := range active {
		c := m.ops[r]
		if on && c.acl.Revoke && c.acl.Key == op.author && m.concurrent(id, r) &&
			(c.author == m.owner || !wasAdmin) {
			return false
		}
	}
	return true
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

// role повертає роль ключа після операцій set.
func (m *model) role(set map[ID]bool, key PublicKey) Role {
	return m.roleOf(set, m.activeACL(set), key)
}

// roleOf читає ACL-3a: спершу дивимося лише на операції власника.
func (m *model) roleOf(set, active map[ID]bool, key PublicKey) Role {
	if key == m.owner {
		return RoleOwner
	}
	byOwner, notAdminGrant := map[ID]bool{}, map[ID]bool{}
	for id := range set {
		op := m.ops[id]
		byOwner[id] = active[id] && op.author == m.owner
		notAdminGrant[id] = active[id] && op.acl.Role != RoleAdmin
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
