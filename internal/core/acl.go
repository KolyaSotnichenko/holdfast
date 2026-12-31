package core

import (
	"fmt"
	"maps"
	"slices"
)

// aclSet це незмінна множина acl-операцій: відсортовані індекси вузлів. Вузли
// між двома acl-операціями ділять одну множину.
type aclSet struct {
	ops []int

	// Кеш для Graph.active і Graph.standingIn.
	active    []int
	resolved  bool // active уже обчислено
	standings map[PublicKey]standing
}

func (s *aclSet) has(i int) bool {
	_, ok := slices.BinarySearch(s.ops, i)
	return ok
}

// unionACL повертає об'єднання множин і, якщо може, використовує одну з них.
func unionACL(sets []*aclSet) *aclSet {
	largest := sets[0]
	for _, s := range sets[1:] {
		if len(s.ops) > len(largest.ops) {
			largest = s
		}
	}
	var extra []int
	for _, s := range sets {
		if s == largest {
			continue
		}
		for _, i := range s.ops {
			if !largest.has(i) {
				extra = append(extra, i)
			}
		}
	}
	if len(extra) == 0 {
		return largest
	}
	ops := append(slices.Clone(largest.ops), extra...)
	slices.Sort(ops)
	return &aclSet{ops: slices.Compact(ops)}
}

// authorize перевіряє права автора op за acl-операціями серед її предків.
func (g *Graph) authorize(op *Op, before *aclSet) error {
	author := g.standingIn(before, op.author)
	role := author.role
	deny := func(why string) error {
		return fmt.Errorf("%w: %s by %q: %s", ErrForbidden, op.Kind(), role, why)
	}
	switch op.Kind() {
	case KindData:
		if !g.mayWrite(author) {
			return deny("no right to write")
		}
	case KindJoin:
		if role != RoleGuest {
			return deny("only an invite key may ask")
		}
	case KindACL:
		change := op.acl
		target := g.standingIn(before, change.Key).role
		switch {
		case role != RoleOwner && role != RoleAdmin:
			return deny("no right to change roles")
		case target == RoleOwner:
			return deny("the owner is fixed by the manifest")
		case role == RoleAdmin && (target == RoleAdmin || change.Role == RoleAdmin):
			return deny("only the owner changes admins")
		case !change.Revoke && change.Role.rank() < target.rank():
			return deny("a grant cannot lower a role, revoke it first")
		case change.Role == RoleReader && !g.manifest.Private:
			return deny("readers exist only in private spaces")
		}
	case KindKeys:
		switch {
		case role != RoleOwner && role != RoleAdmin:
			return deny("no right to share keys")
		case !g.manifest.Private:
			return deny("keys exist only in private spaces")
		}
	case KindHosts, KindRules:
		if role != RoleOwner {
			return deny("only for the owner")
		}
	default:
		return deny("not allowed here")
	}
	return nil
}

// standing це становище ключа в просторі.
type standing struct {
	role Role
	// revoked: ролі немає, бо її відкликано. У відкритому просторі такий ключ
	// заблоковано.
	revoked bool
}

// mayWrite каже, чи дозволяє становище писати дані (ACL-1, ACL-4).
func (g *Graph) mayWrite(s standing) bool {
	switch s.role {
	case RoleOwner, RoleAdmin, RoleWriter:
		return true
	}
	return g.manifest.Open && !s.revoked
}

// Role повертає роль ключа після всіх операцій графа.
func (g *Graph) Role(key PublicKey) Role { return g.standingIn(g.allACL(), key).role }

// MayWrite каже, чи може ключ писати дані після всіх операцій графа.
func (g *Graph) MayWrite(key PublicKey) bool { return g.mayWrite(g.standingIn(g.allACL(), key)) }

// Revoked каже, що ключ не має ролі, бо її відкликано.
func (g *Graph) Revoked(key PublicKey) bool { return g.standingIn(g.allACL(), key).revoked }

// allACL повертає всі acl-операції графа.
func (g *Graph) allACL() *aclSet {
	var sets []*aclSet
	for _, n := range g.nodes {
		if len(n.children) == 0 {
			sets = append(sets, n.after)
		}
	}
	return unionACL(sets)
}

// active повертає операції, чинні в set (ACL-6, пункти 1 і 2): усі операції
// власника й ті операції адмінів, яким не паралельне відкликання власником.
func (g *Graph) active(set *aclSet) []int {
	if set.resolved {
		return set.active
	}
	revoked := map[PublicKey][]int{} // відкликання від власника
	for _, i := range set.ops {
		if op := g.nodes[i].op; op.acl.Revoke && op.author == g.manifest.Owner {
			revoked[op.acl.Key] = append(revoked[op.acl.Key], i)
		}
	}
	for _, i := range set.ops {
		n := &g.nodes[i]
		cut := n.op.author != g.manifest.Owner &&
			slices.ContainsFunc(revoked[n.op.author], func(r int) bool {
				return !n.before.has(r) && !g.nodes[r].before.has(i)
			})
		if !cut {
			set.active = append(set.active, i)
		}
	}
	set.resolved = true
	return set.active
}

// standingIn повертає становище ключа після acl-операцій із set.
func (g *Graph) standingIn(set *aclSet, key PublicKey) standing {
	if s, ok := set.standings[key]; ok {
		return s
	}
	s := g.resolve(g.active(set), key)
	if set.standings == nil {
		set.standings = map[PublicKey]standing{}
	}
	set.standings[key] = s
	return s
}

// resolve повертає становище ключа після чинних операцій active (ACL-3,
// ACL-3a).
func (g *Graph) resolve(active []int, key PublicKey) standing {
	if key == g.manifest.Owner {
		return standing{role: RoleOwner}
	}
	// Хто є адміном, вирішують лише операції власника. Решту ролей визначають
	// усі операції, крім видач admin.
	role := g.resolveRole(active, key, func(op *Op) bool { return op.author == g.manifest.Owner })
	if role != RoleAdmin {
		role = g.resolveRole(active, key, func(op *Op) bool { return op.acl.Role != RoleAdmin })
	}
	return standing{role, role == RoleNone && slices.ContainsFunc(active, func(i int) bool {
		change := g.nodes[i].op.acl
		return change.Revoke && change.Key == key
	})}
}

// Effective повертає чинні операції в канонічному порядку (OP-9). Лише з них
// застосунок будує свій стан. Нова операція може зробити стару нечинною.
func (g *Graph) Effective() []ID {
	all := g.allACL()
	active := &aclSet{ops: g.active(all)}
	revokes := map[PublicKey][]int{}
	for _, i := range active.ops {
		if change := g.nodes[i].op.acl; change.Revoke {
			revokes[change.Key] = append(revokes[change.Key], i)
		}
	}
	// Становище автора за чинними операціями серед предків. Багато операцій
	// мають спільну множину before.
	type view struct {
		before *aclSet
		author PublicKey
	}
	standings := map[view]standing{}
	standingAt := func(n *node) standing {
		v := view{n.before, n.op.author}
		s, ok := standings[v]
		if !ok {
			seen := slices.DeleteFunc(slices.Clone(n.before.ops), func(i int) bool { return !active.has(i) })
			s = g.resolve(seen, n.op.author)
			standings[v] = s
		}
		return s
	}
	seenBy := map[int]map[int]bool{} // відкликання та всі його предки

	effective := func(i int) bool {
		n := &g.nodes[i]
		if n.op.author == g.manifest.Owner {
			return true
		}
		if n.op.acl != nil {
			return active.has(i)
		}
		author := standingAt(n)
		if may := g.mayWrite(author); n.op.join == nil && !may || n.op.join != nil && author.role != RoleGuest {
			return false
		}
		for _, r := range revokes[n.op.author] {
			if n.before.has(r) || author.role == RoleAdmin && g.nodes[r].op.author != g.manifest.Owner {
				continue
			}
			if seenBy[r] == nil {
				seenBy[r] = g.withAncestors([]int{r})
			}
			if !seenBy[r][i] {
				return false
			}
		}
		return true
	}
	var ids []ID
	for _, i := range g.canonicalAll() {
		if effective(i) {
			ids = append(ids, g.nodes[i].op.ID())
		}
	}
	return ids
}

// resolveRole застосовує ACL-3 до тих операцій з active про ключ key, які
// пропускає counts.
func (g *Graph) resolveRole(active []int, key PublicKey, counts func(*Op) bool) Role {
	var grants, revokes []int
	for _, i := range active {
		op := g.nodes[i].op
		if op.acl.Key != key || !counts(op) {
			continue
		}
		if op.acl.Revoke {
			revokes = append(revokes, i)
		} else {
			grants = append(grants, i)
		}
	}
	// Видача діє, лише якщо вона йде після кожного відкликання. Пізніше
	// відкликання її скасовує, паралельне теж.
	grants = slices.DeleteFunc(grants, func(grant int) bool {
		return slices.ContainsFunc(revokes, func(r int) bool { return !g.nodes[grant].before.has(r) })
	})
	// Видачу, яку бачила інша видача, ця інша замінює.
	latest := slices.DeleteFunc(slices.Clone(grants), func(grant int) bool {
		return slices.ContainsFunc(grants, func(other int) bool { return g.nodes[other].before.has(grant) })
	})
	if len(latest) == 0 {
		return RoleNone
	}
	roleOf := func(i int) Role { return g.nodes[i].op.acl.Role }
	if !slices.ContainsFunc(latest, func(i int) bool { return roleOf(i) != roleOf(latest[0]) }) {
		return roleOf(latest[0])
	}
	// Паралельні видачі суперечать одна одній: перемагає остання в порядку OP-6.
	role := RoleNone
	for _, i := range g.canonical(slices.Collect(maps.Keys(g.withAncestors(latest)))) {
		if slices.Contains(latest, i) {
			role = roleOf(i)
		}
	}
	return role
}

// withAncestors повертає множину із заданих вузлів і всіх їхніх предків.
func (g *Graph) withAncestors(nodes []int) map[int]bool {
	seen := map[int]bool{}
	for todo := slices.Clone(nodes); len(todo) > 0; {
		i := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !seen[i] {
			seen[i] = true
			todo = append(todo, g.nodes[i].parents...)
		}
	}
	return seen
}
