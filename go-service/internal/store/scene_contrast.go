package store

import (
	"database/sql"
	"encoding/binary"
	"fmt"
	"math"
	"strconv"
	"strings"
)

func (d *DB) sceneContrastIDs(ids []string, req DeliveryRequest) (map[string]float64, error) {
	q := unitContrastQuery(req.Query)
	if len(q) == 0 || len(ids) <= 1 {
		return map[string]float64{}, nil
	}
	sum, count, err := d.unitVectorSum(req.Model, len(q), ids, nil)
	if err != nil {
		return nil, err
	}
	return d.leaveOneOutContrast(req.Model, q, sum, count, ids, nil)
}

// unitVectorSum is the sum and count of the unit vectors of ids, added in the
// order they are read. seen, when given, is passed each of them.
func (d *DB) unitVectorSum(model string, dim int, ids []string, seen func(string, []float64)) ([]float64, int, error) {
	sum := make([]float64, dim)
	count := 0
	if err := d.unitVectors(model, dim, ids, func(id string, v []float64) {
		count++
		for i := range sum {
			sum[i] += v[i]
		}
		if seen != nil {
			seen(id, v)
		}
	}); err != nil {
		return nil, 0, err
	}
	return sum, count, nil
}

// unitVectors streams the stored vectors of ids as unit vectors, in pages
// of 500. A missing vector table has the same meaning as in similarities
// (no stored vectors of this dimension yet); a vector of another size, zero
// or not finite is skipped. Two streamed passes avoid retaining a
// dimension-sized vector per memory.
func (d *DB) unitVectors(model string, dim int, ids []string, use func(string, []float64)) error {
	vector := make([]float64, dim)
	for start := 0; start < len(ids); start += 500 {
		part := ids[start:min(start+500, len(ids))]
		join, args := documentJoin(model, dim)
		for _, id := range part {
			args = append(args, strings.TrimPrefix(id, "M"))
		}
		stmt := "SELECT m.id,e.vector FROM memories m" + join + " WHERE m.id IN (" + strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ")"
		rows, err := d.sql.Query(stmt, args...)
		if err != nil {
			if strings.Contains(err.Error(), "doesn't exist") {
				return nil
			}
			return err
		}
		for rows.Next() {
			var id int64
			var data sql.RawBytes
			if err := rows.Scan(&id, &data); err != nil {
				rows.Close()
				return err
			}
			if len(data) != dim*4 {
				continue
			}
			var length float64
			for i := range vector {
				vector[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:])))
				length += vector[i] * vector[i]
			}
			if length == 0 || math.IsNaN(length) || math.IsInf(length, 0) {
				continue
			}
			length = math.Sqrt(length)
			for i := range vector {
				vector[i] /= length
			}
			use("M"+strconv.FormatInt(id, 10), vector)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
	}
	return nil
}

// contrastAgainst reuses the general delivery reads. An entering record
// outside that population uses its mean directly.
func (d *DB) contrastAgainst(req DeliveryRequest, sum []float64, count int, ids []string, outside func(string) bool) (map[string]float64, error) {
	return d.leaveOneOutContrast(req.Model, unitContrastQuery(req.Query), sum, count, ids, outside)
}

func unitContrastQuery(query []float32) []float64 {
	var norm float64
	for _, v := range query {
		norm += float64(v) * float64(v)
	}
	if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
		return nil
	}
	norm = math.Sqrt(norm)
	q := make([]float64, len(query))
	for i := range q {
		q[i] = float64(query[i]) / norm
	}
	return q
}

func (d *DB) leaveOneOutContrast(model string, q, sum []float64, count int, ids []string, outside func(string) bool) (map[string]float64, error) {
	return d.leaveOneOutScores(model, q, sum, count, ids, outside, nil)
}

// leaveOneOutScores is leaveOneOutContrast; seen, when given, is passed each
// unit vector read.
func (d *DB) leaveOneOutScores(model string, q, sum []float64, count int, ids []string, outside func(string) bool, seen func(string, []float64)) (map[string]float64, error) {
	out := map[string]float64{}
	if len(q) == 0 || count <= 1 || len(sum) != len(q) {
		return out, nil
	}
	err := d.unitVectors(model, len(q), ids, func(id string, v []float64) {
		denominator, ownWeight := float64(count-1), 1.0
		if outside != nil && outside(id) {
			denominator, ownWeight = float64(count), 0
		}
		var score float64
		for i := range v {
			mean := (sum[i] - ownWeight*v[i]) / denominator
			score += (v[i] - mean) * (q[i] - mean)
		}
		out[id] = score
		if seen != nil {
			seen(id, v)
		}
	})
	return out, err
}

// similaritiesWithSum is similarities and, in the same read, the sum and
// count of the unit vectors (as sceneContrast reads them) of the records
// that have one. Both are computed from the stored values in the same order
// as those two, so the numbers are theirs.
func (d *DB) similaritiesWithSum(model string, query []float32, ids []string) (map[string]float64, []float64, int, error) {
	q, norm, err := similarityQuery(query)
	if err != nil {
		return nil, nil, 0, err
	}
	sim, _, sum, count, err := d.scoreVectors(model, ids, q, norm, nil, 0, true)
	return sim, sum, count, err
}

func similarityQuery(query []float32) ([]float64, float64, error) {
	q := make([]float64, len(query))
	var qnorm float64
	for i, v := range query {
		q[i] = float64(v)
		if math.IsNaN(q[i]) || math.IsInf(q[i], 0) {
			return nil, 0, fmt.Errorf("query vector is not finite")
		}
		qnorm += q[i] * q[i]
	}
	return q, math.Sqrt(qnorm), nil
}

// deliverySimilarities shares the vector stream when both queries read the
// same rows. Different dimensions retain their own table read.
func (d *DB) deliverySimilarities(model string, query, recent []float32, ids []string) (primary, secondary map[string]float64, primaryErr, recentErr error) {
	q, norm, err := similarityQuery(query)
	if err != nil {
		return nil, nil, err, nil
	}
	if len(recent) != len(query) || norm == 0 {
		primary, _, _, _, primaryErr = d.scoreVectors(model, ids, q, norm, nil, 0, false)
		if primaryErr == nil && len(recent) != 0 {
			secondary, recentErr = d.similarities(model, recent, ids)
		}
		return primary, secondary, primaryErr, recentErr
	}
	r, recentNorm, recentErr := similarityQuery(recent)
	primary, secondary, _, _, primaryErr = d.scoreVectors(model, ids, q, norm, r, recentNorm, false)
	return primary, secondary, primaryErr, recentErr
}

func (d *DB) scoreVectors(model string, ids []string, q []float64, qnorm float64, recentQuery []float64, recentNorm float64, withSum bool) (map[string]float64, map[string]float64, []float64, int, error) {
	return d.scoreVectorsSeen(model, ids, q, qnorm, recentQuery, recentNorm, withSum, nil)
}

// scoreVectorsSeen is scoreVectors; seen, when given, is passed the stored
// values and the length of each vector that has a unit vector.
func (d *DB) scoreVectorsSeen(model string, ids []string, q []float64, qnorm float64, recentQuery []float64, recentNorm float64, withSum bool, seen func(string, []float64, float64)) (map[string]float64, map[string]float64, []float64, int, error) {
	dim := len(q)
	sim, recent := map[string]float64{}, map[string]float64{}
	var sum []float64
	count := 0
	if withSum {
		sum = make([]float64, dim)
	}
	if qnorm == 0 {
		return sim, recent, sum, 0, nil
	}
	raw := make([]float64, dim)
	for start := 0; start < len(ids); start += 500 {
		part := ids[start:min(start+500, len(ids))]
		join, args := documentJoin(model, dim)
		for _, id := range part {
			args = append(args, strings.TrimPrefix(id, "M"))
		}
		// the statement similarities reads with: this is its read
		stmt := "SELECT m.id, e.`vector` FROM memories m" + join + " WHERE m.id IN (" +
			strings.TrimSuffix(strings.Repeat("?,", len(part)), ",") + ")"
		rows, err := d.sql.Query(stmt, args...)
		if err != nil {
			if strings.Contains(err.Error(), "doesn't exist") {
				return sim, recent, sum, count, nil
			}
			return nil, nil, nil, 0, err
		}
		for rows.Next() {
			var id int64
			var data sql.RawBytes
			if err := rows.Scan(&id, &data); err != nil {
				rows.Close()
				return nil, nil, nil, 0, err
			}
			if len(data) != dim*4 {
				continue
			}
			var dot, norm, recentDot float64
			for i := 0; i < dim; i++ {
				raw[i] = float64(math.Float32frombits(binary.LittleEndian.Uint32(data[4*i:])))
				dot += raw[i] * q[i]
				norm += raw[i] * raw[i]
			}
			if recentNorm != 0 {
				for i, v := range raw {
					recentDot += v * recentQuery[i]
				}
			}
			length := math.Sqrt(norm)
			key := "M" + strconv.FormatInt(id, 10)
			if s := dot / (length * qnorm); norm != 0 && !math.IsNaN(s) && !math.IsInf(s, 0) {
				sim[key] = s
			}
			if recentNorm != 0 {
				if s := recentDot / (length * recentNorm); norm != 0 && !math.IsNaN(s) && !math.IsInf(s, 0) {
					recent[key] = s
				}
			}
			if norm == 0 || math.IsNaN(norm) || math.IsInf(norm, 0) {
				continue
			}
			if seen != nil {
				seen(key, raw, length)
			}
			if !withSum {
				continue
			}
			for i := range sum {
				sum[i] += raw[i] / length
			}
			count++
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return nil, nil, nil, 0, err
		}
	}
	return sim, recent, sum, count, nil
}
