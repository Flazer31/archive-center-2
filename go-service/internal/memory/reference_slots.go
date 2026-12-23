package memory

import (
	"fmt"
	"strings"
)

// Reference paths address typed scalar slots, never prose. Effect positions are
// their immutable k; list positions are rebased whenever that list is edited.
func ReferenceSlots(m *Memory, visit func(string, *string)) {
	for _, v := range []struct {
		path string
		p    *string
	}{
		{"ref", &m.Ref}, {"at", &m.At}, {"scene", &m.Scene}, {"about", &m.About}, {"owner", &m.Owner},
	} {
		if v.path == "about" {
			aboutSlots(v.path, v.p, visit)
			continue
		}
		visit(v.path, v.p)
	}
	list := func(path string, xs []string) {
		for i := range xs {
			visit(fmt.Sprintf("%s.%d", path, i), &xs[i])
		}
	}
	list("to", m.To)
	list("was", m.Was)
	list("seen_by", m.SeenBy)
	list("unlike", m.Unlike)
	if r := m.Roles; r != nil {
		list("roles.actor", r.Actor)
		list("roles.target", r.Target)
		list("roles.object", r.Object)
		list("roles.place", r.Place)
		list("roles.speaker", r.Speaker)
		list("roles.listener", r.Listener)
	}
	for i := range m.Effects {
		e := &m.Effects[i]
		prefix := fmt.Sprintf("effects.%d", m.EffectSlot(i))
		aboutSlots(prefix+".about", &e.About, visit)
		list(prefix+".was", e.Was)
	}
	if b := m.Basis; b != nil {
		// several sources ("n1,n2") are one slot each; one keeps its path
		parts := strings.Split(b.From, ",")
		for i, p := range parts {
			t := strings.TrimSpace(p)
			path := "basis.from"
			if len(parts) > 1 {
				path = fmt.Sprintf("basis.from.%d", i)
				if t == "" {
					continue
				}
			}
			v := t
			visit(path, &v)
			parts[i] = strings.Replace(p, t, v, 1)
		}
		if mapped := strings.Join(parts, ","); mapped != b.From {
			b.From = mapped
		}
		visit("basis.ref", &b.Ref)
	}
	list("unaware", m.Unaware)
	list("hide_from", m.HideFrom)
	list("allow_to", m.AllowTo)
	for i := range m.Knows {
		k := &m.Knows[i]
		prefix := fmt.Sprintf("knows.%d", i)
		visit(prefix+".who", &k.Who)
		visit(prefix+".from", &k.From)
		visit(prefix+".ref", &k.Ref)
	}
}

// aboutSlots visits an about: a single one keeps its path ("about"); several
// subjects ("N10,N11", "N10+N11") are one slot each ("about.0", "about.1"),
// so each merge rewrites and each unmerge restores only its own part.
func aboutSlots(path string, p *string, visit func(string, *string)) {
	if !CompositeAbout(*p) {
		visit(path, p)
		return
	}
	mapped := MapAboutParts(*p, func(i int, part string) string {
		visit(fmt.Sprintf("%s.%d", path, i), &part)
		return part
	})
	if mapped != *p {
		*p = mapped
	}
}

// BodyReferenceSlots visits both the subject and every audience of a stored
// body event. The same coordinates are used by dependency collection and copy.
func BodyReferenceSlots(e *BodyEvent, visit func(string, *string)) {
	visit("who", &e.Who)
	visit("child", &e.Child)
	list := func(path string, xs []string) {
		for i := range xs {
			visit(fmt.Sprintf("%s.%d", path, i), &xs[i])
		}
	}
	list("partners", e.Partners)
	if p := e.Paternity; p != nil {
		list("paternity.candidates", p.Candidates)
		list("paternity.unaware", p.Unaware)
		list("paternity.learns", p.Learns)
	}
	for i := range e.Knows {
		k := &e.Knows[i]
		prefix := fmt.Sprintf("knows.%d", i)
		visit(prefix+".who", &k.Who)
		visit(prefix+".from", &k.From)
		visit(prefix+".ref", &k.Ref)
	}
	list("unaware", e.Unaware)
	list("hide_from", e.HideFrom)
}
