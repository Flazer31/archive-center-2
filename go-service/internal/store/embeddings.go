package store

import (
	"cmp"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"maps"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"

	"archivecenter2/goservice/internal/provider"
)

// TextHash names a document text for vector reuse.
func TextHash(text string) string {
	sum := sha256.Sum256([]byte(text))
	return hex.EncodeToString(sum[:])
}

// Canonical spaces key vectors by identity and observed dimension. Legacy
// model strings continue to address their isolated old cache.
func embeddingSpaceKey(model string, dim int) string {
	if strings.HasPrefix(model, "space:") {
		return "space:" + TextHash(model+":"+strconv.Itoa(dim))
	}
	return "legacy:" + TextHash(model+":"+strconv.Itoa(dim))
}

const legacyEmbedProvenanceSetting = "legacy_embed_provenance"

type legacyEmbedProvenance struct {
	HasSettings  *bool  `json:"has_settings"`
	Provider     string `json:"provider"`
	URL          string `json:"url"`
	Model        string `json:"model"`
	DeploymentID string `json:"deployment_id"`
	HasKey       bool   `json:"has_key"`
}

// Read only the embedding settings' metadata. No key decryption is needed
// during schema migration or when checking the provenance of old vectors.
func readEmbedProvenance(ctx context.Context, tx *sql.Tx) (legacyEmbedProvenance, error) {
	var p legacyEmbedProvenance
	var hasSettings bool
	err := tx.QueryRowContext(ctx, `SELECT COUNT(*)>0,
		COALESCE(MAX(CASE WHEN name='embed_provider' THEN value END),''),
		COALESCE(MAX(CASE WHEN name='embed_url' THEN value END),''),
		COALESCE(MAX(CASE WHEN name='embed_model' THEN value END),''),
		COALESCE(MAX(CASE WHEN name='embed_deployment' THEN value END),''),
		COALESCE(MAX(CASE WHEN name='embed_key' AND value<>'' THEN 1 ELSE 0 END),0)=1
		FROM settings WHERE name IN ('embed_provider','embed_url','embed_model','embed_deployment','embed_key')`).Scan(
		&hasSettings, &p.Provider, &p.URL, &p.Model, &p.DeploymentID, &p.HasKey)
	p.HasSettings = &hasSettings
	return p, err
}

func captureLegacyEmbedProvenanceIfPresent(ctx context.Context, tx *sql.Tx) error {
	var hasLegacy bool
	if err := tx.QueryRowContext(ctx, `SELECT EXISTS(SELECT 1 FROM embedding_models WHERE space_key='' OR space_key LIKE 'legacy:%')`).Scan(&hasLegacy); err != nil {
		return err
	}
	if !hasLegacy {
		return nil
	}
	p, err := readEmbedProvenance(ctx, tx)
	if err != nil {
		return err
	}
	raw, err := json.Marshal(p)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, `INSERT IGNORE INTO settings(name,value) VALUES (?,?)`, legacyEmbedProvenanceSetting, string(raw))
	return err
}

func legacyAdoptionRefusal(p legacyEmbedProvenance, captured, saved bool, e *provider.Embedder) string {
	if !captured {
		return "legacy embedding provenance was not captured during migration"
	}
	if p.HasSettings == nil {
		return "invalid legacy embedding provenance"
	}
	hasMetadata := strings.TrimSpace(p.Provider) != "" || strings.TrimSpace(p.URL) != "" || strings.TrimSpace(p.Model) != "" || strings.TrimSpace(p.DeploymentID) != "" || p.HasKey
	if !*p.HasSettings {
		if hasMetadata {
			return "contradictory legacy embedding provenance"
		}
		if saved {
			return "legacy embedding provenance unavailable for an interactive settings change"
		}
		if e.Provider() != "voyageai" {
			return "legacy embedding provenance missing for non-default provider"
		}
		return ""
	}
	if !hasMetadata {
		return "incomplete legacy embedding provenance"
	}
	provProvider := strings.TrimSpace(p.Provider)
	if provProvider == "" {
		provProvider = "voyageai"
	}
	if provProvider != e.Provider() {
		return "legacy embedding provider differs from current provider"
	}
	if strings.TrimSpace(p.DeploymentID) != "" || !provider.CanonicalLegacyConfigEligible(provProvider, p.URL, p.DeploymentID) {
		return "legacy embedding endpoint or deployment is not canonical"
	}
	if strings.TrimSpace(p.Model) != "" {
		if p.Model != e.Model() && p.Model != e.VectorModel() {
			return "legacy embedding model differs from current model"
		}
	} else if provProvider != "voyageai" {
		info, _ := provider.FindEmbed(provProvider)
		if info.DefaultModel == "" || e.Model() != info.DefaultModel {
			return "legacy embedding model differs from current model"
		}
	}
	return ""
}

// AdoptCanonicalLegacySpace moves a compatible, unambiguous legacy cache
// into a canonical space and reconnects its current document revisions. A
// space already begun in the same dimension keeps its own vectors and takes
// the legacy ones it lacks; dimensions are never mixed.
func (d *DB) AdoptCanonicalLegacySpace(e *provider.Embedder, saved bool) (bool, error) {
	if !e.CanonicalLegacyEligible() {
		return false, nil
	}
	spaceNamespace, legacyVectorModel := e.SpaceKey(), e.VectorModel()
	end := d.beginVectorWrite()
	defer end()
	tx, err := d.sql.Begin()
	if err != nil {
		return false, err
	}
	defer tx.Rollback()
	var spaceCount, spaceDim int
	var spaceKey string
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(dim),0), COALESCE(MAX(space_key),'') FROM embedding_models WHERE model=? AND space_key LIKE 'space:%' FOR UPDATE`, spaceNamespace).Scan(&spaceCount, &spaceDim, &spaceKey); err != nil {
		return false, err
	}
	var legacyCount, dim int
	var legacyKey string
	if err := tx.QueryRow(`SELECT COUNT(*), COALESCE(MAX(dim),0), COALESCE(MAX(space_key),'') FROM embedding_models WHERE model=? AND space_key LIKE 'legacy:%' FOR UPDATE`, legacyVectorModel).Scan(&legacyCount, &dim, &legacyKey); err != nil || legacyCount != 1 {
		return false, err
	}
	newKey := embeddingSpaceKey(spaceNamespace, dim)
	if spaceCount > 1 || spaceCount == 1 && (spaceDim != dim || spaceKey != newKey) {
		log.Printf("embedding: legacy vectors not auto-adopted: existing canonical space does not match legacy vectors")
		return false, nil
	}
	var raw string
	var p legacyEmbedProvenance
	err = tx.QueryRow(`SELECT value FROM settings WHERE name=?`, legacyEmbedProvenanceSetting).Scan(&raw)
	captured := err == nil
	switch err {
	case nil:
		if err := json.Unmarshal([]byte(raw), &p); err != nil {
			return false, fmt.Errorf("invalid legacy embedding provenance")
		}
	case sql.ErrNoRows:
		// Earlier v20 builds did not capture provenance. The current settings
		// may have changed since migration.
	default:
		return false, err
	}
	if reason := legacyAdoptionRefusal(p, captured, saved, e); reason != "" {
		log.Printf("embedding: legacy vectors not auto-adopted: %s", reason)
		return false, nil
	}
	table := fmt.Sprintf("embedding_vectors_%d", dim)
	var tables int
	if err := tx.QueryRow(`SELECT COUNT(*) FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?`, table).Scan(&tables); err != nil || tables != 1 {
		return false, err
	}
	if _, err := tx.Exec(`INSERT IGNORE INTO embedding_models (model, dim, space_key) VALUES (?,?,?)`, spaceNamespace, dim, newKey); err != nil {
		return false, err
	}
	if _, err := tx.Exec("INSERT IGNORE INTO "+table+" (space_key, text_hash, `vector`, created_at) SELECT ?, text_hash, `vector`, created_at FROM "+table+" WHERE space_key=?", newKey, legacyKey); err != nil {
		return false, err
	}
	if _, err := tx.Exec("DELETE FROM "+table+" WHERE space_key=?", legacyKey); err != nil {
		return false, err
	}
	if _, err := tx.Exec(`DELETE FROM embedding_models WHERE space_key=?`, legacyKey); err != nil {
		return false, err
	}
	// A link left at an older revision advances. doc_hash is set first: the
	// assignments run in order, and both compare the stored revision.
	if _, err := tx.Exec(`INSERT INTO memory_embedding_links (memory_id, space_key, doc_hash, doc_revision)
		SELECT m.id, ?, m.doc_hash, m.doc_revision FROM memories m JOIN `+table+` e ON e.space_key=? AND e.text_hash=m.doc_hash WHERE m.doc_hash<>''
		ON DUPLICATE KEY UPDATE
			doc_hash=IF(memory_embedding_links.doc_revision<VALUES(doc_revision), VALUES(doc_hash), memory_embedding_links.doc_hash),
			doc_revision=IF(memory_embedding_links.doc_revision<VALUES(doc_revision), VALUES(doc_revision), memory_embedding_links.doc_revision)`, spaceNamespace, newKey); err != nil {
		return false, err
	}
	if err := tx.Commit(); err != nil {
		return false, err
	}
	return true, nil
}

// HaveEmbeddings reports which of the text hashes already have a vector of
// the model.
func (d *DB) HaveEmbeddings(model string, hashes []string) (map[string]bool, error) {
	return d.HaveEmbeddingsContext(context.Background(), model, hashes)
}

func (d *DB) HaveEmbeddingsContext(ctx context.Context, model string, hashes []string) (map[string]bool, error) {
	have := map[string]bool{}
	if len(hashes) == 0 {
		return have, nil
	}
	dim, err := d.embeddingDimensionContext(ctx, model)
	if err != nil || dim == 0 {
		return have, err
	}
	for start := 0; start < len(hashes); start += 500 {
		part := hashes[start:min(start+500, len(hashes))]
		args := []any{embeddingSpaceKey(model, dim)}
		for _, h := range part {
			args = append(args, h)
		}
		q := fmt.Sprintf(`SELECT text_hash FROM embedding_vectors_%d WHERE space_key=? AND text_hash IN (`, dim) + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + `)`
		err := eachOnContext(ctx, d.sql, q, args, func(rows *sql.Rows) error {
			var h string
			if err := rows.Scan(&h); err != nil {
				return err
			}
			have[h] = true
			return nil
		})
		if err != nil {
			if d.forgetMissingVectorTable(dim, err) {
				return map[string]bool{}, nil
			}
			return nil, err
		}
	}
	return have, nil
}

// SaveEmbeddings stores vectors of the model by text hash (a vector already
// stored is kept).
func (d *DB) SaveEmbeddings(model string, hashes []string, vectors [][]float32) error {
	return d.SaveEmbeddingsContext(context.Background(), model, hashes, vectors)
}

func (d *DB) SaveEmbeddingsContext(ctx context.Context, model string, hashes []string, vectors [][]float32) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("saveEmbeddings: %w", resultErr)
		}
	}()
	if len(hashes) != len(vectors) {
		return fmt.Errorf("embedding hashes/vectors length mismatch: %d/%d", len(hashes), len(vectors))
	}
	if len(hashes) == 0 {
		return nil
	}
	dim := len(vectors[0])
	if dim == 0 {
		return fmt.Errorf("embedding model %q: empty vector", model)
	}
	for _, v := range vectors {
		if len(v) != dim {
			return fmt.Errorf("embedding model %q: mixed vector dimensions %d and %d", model, dim, len(v))
		}
	}
	storedDim, err := d.embeddingDimensionContext(ctx, model)
	if err != nil {
		return err
	}
	if storedDim != 0 && storedDim != dim && !strings.HasPrefix(model, "space:") {
		return fmt.Errorf("embedding model %q: dimension %d does not match stored dimension %d", model, dim, storedDim)
	}
	// DDL commits implicitly in MariaDB, so make the dimension's table before
	// starting the transaction that registers the model and stores its vectors.
	end := d.beginVectorWrite()
	defer end()
	table := fmt.Sprintf("embedding_vectors_%d", dim)
	if err := d.ensureVectorTable(ctx, dim, table); err != nil {
		return err
	}
	var insertErr error
	defer func() {
		d.forgetMissingVectorTable(dim, insertErr)
	}()
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	// The model row serializes first saves too: concurrent calls cannot
	// register different dimensions for the same model.
	key := embeddingSpaceKey(model, dim)
	if _, err := tx.ExecContext(ctx, `INSERT INTO embedding_models (model, dim, space_key) VALUES (?,?,?) ON DUPLICATE KEY UPDATE model=model`, model, dim, key); err != nil {
		return err
	}
	if err := tx.QueryRowContext(ctx, `SELECT dim FROM embedding_models WHERE space_key=?`, key).Scan(&storedDim); err != nil {
		return err
	}
	if storedDim != dim {
		return fmt.Errorf("embedding model %q: dimension %d does not match stored dimension %d", model, dim, storedDim)
	}
	now := time.Now().UTC()
	// Several rows go in one statement, bounded in rows and bytes. A row over
	// the bound by itself is written alone, as every row was before. The first
	// of equal hashes is kept, in one statement as in two.
	limit := embeddingBatchBytes
	if d.maxAllowedPacket > 0 {
		// room for a statement written out as text, its bytes escaped
		limit = min(limit, int(d.maxAllowedPacket/4))
	}
	var args []any
	rows, size := 0, 0
	write := func() error {
		if rows == 0 {
			return nil
		}
		// Keep prepared-statement bytes binary rather than converting them
		// through the connection's character set (tables made before 1.1 hold
		// them in a VECTOR column, which validates the length).
		_, insertErr = tx.ExecContext(ctx, `INSERT INTO `+table+" (space_key, text_hash, `vector`, created_at) VALUES "+strings.TrimSuffix(strings.Repeat("(?,?,CAST(? AS BINARY),?),", rows), ",")+" ON DUPLICATE KEY UPDATE text_hash=text_hash", args...)
		args, rows, size = nil, 0, 0
		return insertErr
	}
	for i, h := range hashes {
		b := make([]byte, 4*len(vectors[i]))
		for j, f := range vectors[i] {
			binary.LittleEndian.PutUint32(b[4*j:], math.Float32bits(f))
		}
		charge := len(b) + len(key) + len(h) + 128
		if rows == embeddingBatchRows || size+charge > limit {
			if err := write(); err != nil {
				return err
			}
		}
		args = append(args, key, h, b, now)
		rows++
		size += charge
	}
	if err := write(); err != nil {
		return err
	}
	return tx.Commit()
}

func (d *DB) ensureVectorTable(ctx context.Context, dim int, table string) error {
	d.vectorTableMu.Lock()
	defer d.vectorTableMu.Unlock()
	if d.ensuredVectorTables[dim] {
		return nil
	}
	if _, err := d.sql.ExecContext(ctx, fmt.Sprintf(`CREATE TABLE IF NOT EXISTS %s (
		space_key VARCHAR(191) NOT NULL,
		text_hash CHAR(64) NOT NULL,
		`+"`vector`"+` MEDIUMBLOB NOT NULL,
		created_at DATETIME(6) NOT NULL,
		PRIMARY KEY (space_key, text_hash)
	) DEFAULT CHARSET=utf8mb4 COLLATE=utf8mb4_bin`, table)); err != nil {
		return err
	}
	if d.ensuredVectorTables == nil {
		d.ensuredVectorTables = map[int]bool{}
	}
	d.ensuredVectorTables[dim] = true
	return nil
}

func (d *DB) forgetMissingVectorTable(dim int, err error) bool {
	var mysqlErr *mysql.MySQLError
	if !errors.As(err, &mysqlErr) || mysqlErr.Number != 1146 {
		return false
	}
	d.vectorTableMu.Lock()
	delete(d.ensuredVectorTables, dim)
	d.vectorTableMu.Unlock()
	return true
}

// One statement of SaveEmbeddings, and the memories of one statement of
// setDocHashes.
const (
	embeddingBatchBytes = 4 << 20
	embeddingBatchRows  = 100
	docHashBatch        = 100
)

// Embedding reads one stored vector.
func (d *DB) Embedding(model, hash string) ([]float32, bool, error) {
	dim, err := d.embeddingDimension(model)
	if err != nil || dim == 0 {
		return nil, false, err
	}
	var b []byte
	err = d.sql.QueryRow(fmt.Sprintf("SELECT `vector` FROM embedding_vectors_%d WHERE space_key=? AND text_hash=?", dim), embeddingSpaceKey(model, dim), hash).Scan(&b)
	if err == sql.ErrNoRows {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, err
	}
	v := make([]float32, len(b)/4)
	for i := range v {
		v[i] = math.Float32frombits(binary.LittleEndian.Uint32(b[4*i:]))
	}
	return v, true, nil
}

func (d *DB) embeddingDimension(model string) (int, error) {
	return d.embeddingDimensionContext(context.Background(), model)
}

func (d *DB) embeddingDimensionContext(ctx context.Context, model string) (int, error) {
	var dim int
	// A family that returned multiple dimensions has no unambiguous cache
	// until the caller supplies an actual query vector dimension.
	prefix := "legacy:%"
	if strings.HasPrefix(model, "space:") {
		prefix = "space:%"
	}
	err := d.sql.QueryRowContext(ctx, `SELECT CASE WHEN COUNT(*)=1 THEN MAX(dim) ELSE 0 END FROM embedding_models WHERE model=? AND space_key LIKE ?`, model, prefix).Scan(&dim)
	return dim, err
}

func (d *DB) EmbeddingSpace(model string) (string, int, error) {
	dim, err := d.embeddingDimension(model)
	if err != nil || dim == 0 {
		return "", dim, err
	}
	return embeddingSpaceKey(model, dim), dim, nil
}

// SetDocHashes connects M<id> memories to their current document text before
// calling a vector provider. These derived links do not change memory content.
func (d *DB) SetDocHashes(hashes map[string]string, expected ...map[string]int64) error {
	return d.setDocHashes(context.Background(), "", hashes, expected...)
}

// SetSpaceDocHashes requires the document revision observed with each hashed
// memory. A nil expected map, missing entry, or stale revision is not a
// wildcard: the update and space link only match the supplied revision.
func (d *DB) SetSpaceDocHashes(model string, hashes map[string]string, expected map[string]int64) error {
	return d.SetSpaceDocHashesContext(context.Background(), model, hashes, expected)
}

func (d *DB) SetSpaceDocHashesContext(ctx context.Context, model string, hashes map[string]string, expected map[string]int64) error {
	return d.setDocHashes(ctx, model, hashes, expected)
}

func (d *DB) setDocHashes(ctx context.Context, model string, hashes map[string]string, expected ...map[string]int64) (resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("setDocHashes: %w", resultErr)
		}
	}()
	if len(hashes) == 0 {
		return nil
	}
	// every id is read before anything is written, in one order
	rows := make([]docHashRow, 0, len(hashes))
	for _, id := range slices.Sorted(maps.Keys(hashes)) {
		n, err := strconv.ParseInt(strings.TrimPrefix(id, "M"), 10, 64)
		if err != nil {
			return fmt.Errorf("memory document id %q: %w", id, err)
		}
		row := docHashRow{id: n, hash: hashes[id]}
		if len(expected) != 0 {
			row.revision = expected[0][id] // 0, which no document has, when missing
		}
		rows = append(rows, row)
	}
	slices.SortStableFunc(rows, func(a, b docHashRow) int { return cmp.Compare(a.id, b.id) })
	end := d.beginVectorWrite()
	defer end()
	for start := 0; start < len(rows); {
		if err := ctx.Err(); err != nil {
			return err
		}
		// two spellings of one id ("M7", "7") go in separate statements, one
		// after the other
		end := start + 1
		for end < len(rows) && end-start < docHashBatch && rows[end].id != rows[end-1].id {
			end++
		}
		if err := d.commitDocHashes(ctx, model, rows[start:end], len(expected) != 0); err != nil {
			return err
		}
		start = end
	}
	return nil
}

func (d *DB) commitDocHashes(ctx context.Context, model string, rows []docHashRow, revisions bool) error {
	tx, err := d.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	if err := writeDocHashes(ctx, tx, model, rows, revisions); err != nil {
		return err
	}
	return tx.Commit()
}

type docHashRow struct {
	id       int64
	hash     string
	revision int64
}

// writeDocHashes writes distinct memories' document hashes, and their links
// to a canonical space, with one statement each. Every row keeps its own
// condition, so a stale revision leaves its row alone and an unchanged hash
// is not written. The hashes are parameters compared with the columns
// themselves (no derived table), so the columns' collation decides. The
// primary key is named because a scan of a small table would lock the rows of
// other memories too.
func writeDocHashes(ctx context.Context, tx *sql.Tx, model string, rows []docHashRow, revisions bool) error {
	n := len(rows)
	either := func(condition string) string {
		return "id IN (" + strings.TrimSuffix(strings.Repeat("?,", n), ",") + ") AND (" + strings.TrimSuffix(strings.Repeat("("+condition+") OR ", n), " OR ") + ")"
	}
	hashOf := "CASE id" + strings.Repeat(" WHEN ? THEN ?", n) + " END"
	var ids, picks []any
	for _, r := range rows {
		ids = append(ids, r.id)
		picks = append(picks, r.id, r.hash)
	}
	condition := "id=? AND doc_hash<>?"
	if revisions {
		condition += " AND doc_revision=?"
	}
	args := append(slices.Clone(picks), ids...)
	for _, r := range rows {
		args = append(args, r.id, r.hash)
		if revisions {
			args = append(args, r.revision)
		}
	}
	if _, err := tx.ExecContext(ctx, "UPDATE memories FORCE INDEX (PRIMARY) SET doc_hash="+hashOf+" WHERE "+either(condition), args...); err != nil {
		return err
	}
	if !strings.HasPrefix(model, "space:") {
		return nil
	}
	args = append([]any{model}, picks...)
	args = append(args, ids...)
	for _, r := range rows {
		args = append(args, r.id, r.revision)
	}
	_, err := tx.ExecContext(ctx, `INSERT INTO memory_embedding_links(memory_id,space_key,doc_hash,doc_revision)
		SELECT id,?,`+hashOf+`,doc_revision FROM memories FORCE INDEX (PRIMARY) WHERE `+either("id=? AND doc_revision=?")+`
		ON DUPLICATE KEY UPDATE doc_hash=VALUES(doc_hash),doc_revision=VALUES(doc_revision)`, args...)
	return err
}

// VectorsWaiting counts the memories indexing has given a text whose vector
// of the model is not stored yet (a failed or not yet run index; after a
// model change, all of them until they are indexed again).
func (d *DB) VectorsWaiting(model string) (_ int, resultErr error) {
	defer func() {
		if resultErr != nil {
			resultErr = fmt.Errorf("vectorsWaiting: %w", resultErr)
		}
	}()
	var n int
	dim, err := d.embeddingDimension(model)
	if err != nil {
		return 0, err
	}
	if dim == 0 {
		err = d.sql.QueryRow(`SELECT COUNT(*) FROM memories WHERE doc_hash<>''`).Scan(&n)
		return n, err
	}
	if strings.HasPrefix(model, "space:") {
		err = d.sql.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM memories m
			LEFT JOIN memory_embedding_links l ON l.memory_id=m.id AND l.space_key=? AND l.doc_revision=m.doc_revision
			LEFT JOIN embedding_vectors_%d e ON e.space_key=? AND e.text_hash=l.doc_hash WHERE m.doc_hash<>'' AND e.text_hash IS NULL`, dim), model, embeddingSpaceKey(model, dim)).Scan(&n)
		return n, err
	}
	err = d.sql.QueryRow(fmt.Sprintf(`SELECT COUNT(*) FROM memories m LEFT JOIN embedding_vectors_%d e ON e.space_key=? AND e.text_hash=m.doc_hash WHERE m.doc_hash<>'' AND e.text_hash IS NULL`, dim), embeddingSpaceKey(model, dim)).Scan(&n)
	return n, err
}

// LinkedDocHashesContext returns each memory's current document link in a
// canonical space. Legacy models use the document hash on the memory itself.
func (d *DB) LinkedDocHashesContext(ctx context.Context, model string, jobs []int64) (map[string]string, error) {
	if !strings.HasPrefix(model, "space:") {
		return nil, nil
	}
	linked := make(map[string]string)
	err := inJobChunksOf(jobs, largeBatch, func(in string, args []any) error {
		q := `SELECT m.id,l.doc_hash FROM memories m
			JOIN memory_embedding_links l ON l.memory_id=m.id AND l.space_key=? AND l.doc_revision=m.doc_revision
			WHERE m.job_id IN ` + in
		return eachOnContext(ctx, d.sql, q, append([]any{model}, args...), func(rows *sql.Rows) error {
			var id int64
			var hash string
			if err := rows.Scan(&id, &hash); err != nil {
				return err
			}
			linked["M"+strconv.FormatInt(id, 10)] = hash
			return nil
		})
	})
	if err != nil {
		return nil, fmt.Errorf("linkedDocHashes: %w", err)
	}
	return linked, nil
}

// JobsNeedingVectorsContext keeps jobs with no memories or with any memory
// missing a vector linked at its current revision in the requested space.
func (d *DB) JobsNeedingVectorsContext(ctx context.Context, model string, jobs []int64) ([]int64, error) {
	if len(jobs) == 0 || !strings.HasPrefix(model, "space:") {
		return jobs, nil
	}
	dim, err := d.embeddingDimensionContext(ctx, model)
	if err != nil {
		return nil, fmt.Errorf("jobsNeedingVectors: %w", err)
	}
	if dim == 0 {
		return jobs, nil
	}
	complete := make(map[int64]bool, len(jobs))
	err = inJobChunksOf(jobs, largeBatch, func(in string, args []any) error {
		q := fmt.Sprintf(`SELECT m.job_id FROM memories m
			LEFT JOIN memory_embedding_links l ON l.memory_id=m.id AND l.space_key=? AND l.doc_revision=m.doc_revision
			LEFT JOIN embedding_vectors_%d e ON e.space_key=? AND e.text_hash=l.doc_hash
			WHERE m.job_id IN %s GROUP BY m.job_id
			HAVING SUM(m.doc_hash='' OR e.text_hash IS NULL)=0`, dim, in)
		return eachOnContext(ctx, d.sql, q, append([]any{model, embeddingSpaceKey(model, dim)}, args...), func(rows *sql.Rows) error {
			var job int64
			if err := rows.Scan(&job); err != nil {
				return err
			}
			complete[job] = true
			return nil
		})
	})
	if err != nil {
		if d.forgetMissingVectorTable(dim, err) {
			return jobs, nil
		}
		return nil, fmt.Errorf("jobsNeedingVectors: %w", err)
	}
	needed := make([]int64, 0, len(jobs)-len(complete))
	for _, job := range jobs {
		if !complete[job] {
			needed = append(needed, job)
		}
	}
	return needed, nil
}

func documentJoin(model string, dim int) (string, []any) {
	hash := "m.doc_hash"
	join := ""
	args := []any{}
	if strings.HasPrefix(model, "space:") {
		join = " JOIN memory_embedding_links l ON l.memory_id=m.id AND l.space_key=? AND l.doc_revision=m.doc_revision"
		hash = "l.doc_hash"
		args = append(args, model)
	}
	return join + fmt.Sprintf(" JOIN embedding_vectors_%d e ON e.space_key=? AND e.text_hash=%s", dim, hash), append(args, embeddingSpaceKey(model, dim))
}
