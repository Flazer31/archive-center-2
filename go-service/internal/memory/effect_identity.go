package memory

import "strconv"

// EffectSlot is the permanent local suffix of an effect reference. Legacy
// details without a suffix use the stored position until migrated.
func (m Memory) EffectSlot(i int) int {
	if m.Effects[i].EffectUID != 0 {
		return m.Effects[i].EffectUID
	}
	return i + 1
}

func (m Memory) EffectRef(i int) string {
	return m.ID + "." + strconv.Itoa(m.EffectSlot(i))
}

func (m KnownMemory) EffectRef(i int) string {
	return m.ID + "." + strconv.Itoa(m.EffectSlot(i))
}

func (m Memory) EffectAtSlot(slot int) (Effect, bool) {
	for i, effect := range m.Effects {
		if m.EffectSlot(i) == slot {
			return effect, true
		}
	}
	return Effect{}, false
}

func (m *Memory) EnsureEffectUIDs() {
	for i := range m.Effects {
		slot := m.EffectSlot(i)
		m.Effects[i].EffectUID = slot
		m.EffectSeq = max(m.EffectSeq, slot)
	}
}
