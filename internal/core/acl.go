package core

import (
	"fmt"
	"slices"
)

// aclSet це незмінна множина acl-операцій: відсортовані індекси вузлів. Вузли
// між двома acl-операціями ділять одну множину.
type aclSet struct {
	ops   []int
	roles map[PublicKey]Role // кеш для Graph.roleIn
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
	role := g.roleIn(before, op.author)
	deny := func(why string) error {
		return fmt.Errorf("%w: %s by %q: %s", ErrForbidden, op.Kind(), role, why)
	}
	switch op.Kind() {
	case KindData:
		if role != RoleOwner && role != RoleAdmin && role != RoleWriter && !g.manifest.Open {
			return deny("no right to write")
		}
	case KindACL:
		change := op.acl
		target := g.roleIn(before, change.Key)
		switch {
		case role != RoleOwner && role != RoleAdmin:
			return deny("no right to change roles")
		case target == RoleOwner:
			return deny("the owner is fixed by the manifest")
		case role == RoleAdmin && (target == RoleAdmin || change.Role == RoleAdmin):
			return deny("only the owner changes admins")
		case change.Role == RoleReader && !g.manifest.Private:
			return deny("readers exist only in private spaces")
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

// Role повертає роль ключа після всіх операцій графа.
func (g *Graph) Role(key PublicKey) Role {
	var sets []*aclSet
	for _, n := range g.nodes {
		if len(n.children) == 0 {
			sets = append(sets, n.after)
		}
	}
	return g.roleIn(unionACL(sets), key)
}

// roleIn повертає роль ключа після acl-операцій із set (ACL-3, ACL-3a).
func (g *Graph) roleIn(set *aclSet, key PublicKey) Role {
	if key == g.manifest.Owner {
		return RoleOwner
	}
	if role, ok := set.roles[key]; ok {
		return role
	}
	// Хто є адміном, вирішують лише операції власника. Решту ролей визначають
	// усі операції, крім видач admin.
	role := g.resolveRole(set, key, func(op *Op) bool { return op.author == g.manifest.Owner })
	if role != RoleAdmin {
		role = g.resolveRole(set, key, func(op *Op) bool { return op.acl.Role != RoleAdmin })
	}
	if set.roles == nil {
		set.roles = map[PublicKey]Role{}
	}
	set.roles[key] = role
	return role
}

// resolveRole застосовує ACL-3 до тих операцій із set про ключ key, які пропускає
// counts.
func (g *Graph) resolveRole(set *aclSet, key PublicKey, counts func(*Op) bool) Role {
	var grants, revokes []int
	for _, i := range set.ops {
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
	for _, i := range g.canonical(g.withAncestors(latest)) {
		if slices.Contains(latest, i) {
			role = roleOf(i)
		}
	}
	return role
}

// withAncestors повертає задані вузли та всіх їхніх предків.
func (g *Graph) withAncestors(nodes []int) []int {
	seen := map[int]bool{}
	var out []int
	for todo := slices.Clone(nodes); len(todo) > 0; {
		i := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		if !seen[i] {
			seen[i] = true
			out = append(out, i)
			todo = append(todo, g.nodes[i].parents...)
		}
	}
	return out
}
