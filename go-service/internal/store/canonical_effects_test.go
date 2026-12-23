package store

// The effect mirror was removed. Inspect the canonical detail's actual
// persisted values and permanent suffix in SQL for the existing regressions.
const canonicalEffectsSQL = `(SELECT m.id AS memory_id, e.k,
	COALESCE(e.about,'') AS about, COALESCE(e.slot,'') AS slot,
	COALESCE(e.before_value,'') AS before_value, COALESCE(e.value,'') AS value,
	COALESCE(e.delta,'') AS delta, COALESCE(e.was,'[]') AS was,
	COALESCE(e.status,'') AS status
	FROM memories m JOIN JSON_TABLE(m.detail,'$.effects[*]' COLUMNS(
		k INT PATH '$.effect_uid', about LONGTEXT PATH '$.about',
		slot LONGTEXT PATH '$.slot', before_value LONGTEXT PATH '$.before',
		value LONGTEXT PATH '$.value', delta LONGTEXT PATH '$.delta',
		was JSON PATH '$.was', status LONGTEXT PATH '$.status')) e)`
