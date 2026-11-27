//nolint:goconst // Matching state strings are persisted wire values.
package procurement

import (
	"errors"
	"fmt"
	"slices"
	"strings"

	"git.limits.run/ksg/ai_forge/backend/service/procurement/matching"
)

type EvaluationRow struct {
	Source         string    `json:"source"`
	ExternalID     string    `json:"externalId"`
	Lot            string    `json:"lot,omitempty"`
	Document       string    `json:"document"`
	SHA256         string    `json:"sha256"`
	Number         string    `json:"number"`
	RequestedSKU   string    `json:"requestedSKU,omitempty"`
	Requirements   string    `json:"requirements,omitempty"`
	Generation     string    `json:"catalogGeneration,omitempty"`
	Allowed        [][]int64 `json:"allowedProductSets,omitempty"`
	Absent         bool      `json:"verifiedAbsent,omitempty"`
	ForbiddenExact []int64   `json:"forbiddenExact,omitempty"`
}
type MatchingMetrics struct {
	Labeled        int `json:"labeledRows"`
	MissingRows    int `json:"missingOrAmbiguousRows"`
	KnownPositive  int `json:"knownPositive"`
	PoolHits       int `json:"poolHits"`
	CorrectInPool  int `json:"correctWhenInPool"`
	Confirmed      int `json:"judgeableConfirmed"`
	Wrong          int `json:"wrongConfirmed"`
	VerifiedAbsent int `json:"verifiedAbsent"`
	FalseOnAbsent  int `json:"falseOnAbsent"`
}

func MeasureMatching(truth []EvaluationRow, result MatchingResult) (MatchingMetrics, error) {
	var m MatchingMetrics
	byNumber := map[string][]MatchedItem{}
	for _, item := range result.Items {
		n := strings.TrimSuffix(strings.TrimSpace(item.Line.Number), ".")
		byNumber[n] = append(byNumber[n], item)
	}
	seen := map[string]bool{}
	for _, r := range truth {
		n := strings.TrimSuffix(strings.TrimSpace(r.Number), ".")
		if err := r.validate(n, seen[n], result); err != nil {
			return m, err
		}
		seen[n] = true
		m.Labeled++
		if r.Absent {
			m.VerifiedAbsent++
		}
		if len(r.Allowed) > 0 {
			m.KnownPositive++
		}
		if len(byNumber[n]) != 1 {
			m.MissingRows++
			continue
		}
		item := byNumber[n][0]
		if !slices.Contains([]string{"matched", noCatalogMatch, "needs_data"}, item.Match.State) {
			return m, fmt.Errorf("row %s has no finished decision", n)
		}
		if r.RequestedSKU != "" && !strings.EqualFold(item.Line.Value("sku"), r.RequestedSKU) {
			m.MissingRows++
			continue
		}
		if err := m.measureRow(r, item); err != nil {
			return m, err
		}
	}
	return m, nil
}
func (r EvaluationRow) validate(n string, duplicate bool, result MatchingResult) error {
	if n == "" || duplicate || !r.Absent && len(r.Allowed) == 0 && len(r.ForbiddenExact) == 0 {
		return errors.New("incomplete or duplicate evaluation label")
	}
	if (r.Absent || len(r.Allowed) > 0) && (r.Generation == "" || r.Generation != result.Generation) {
		return errors.New("expected catalog generation does not match results")
	}
	if r.Absent && len(r.Allowed) > 0 {
		return errors.New("conflicting evaluation labels")
	}

	if r.SHA256 != "" &&
		!slices.ContainsFunc(
			result.Requirements.Sources,
			func(s matching.Source) bool { return s.Version == r.SHA256 },
		) {

		return errors.New("label document version differs from evaluation result")
	}
	return nil
}
func (m *MatchingMetrics) measureRow(r EvaluationRow, item MatchedItem) error {
	chosen := chosenIDs(item)
	hit, correct := false, false
	for _, set := range r.Allowed {
		if len(set) == 0 {
			return errors.New("empty allowed product set")
		}
		hit = hit || containsSet(item.Match.Candidates, set)
		correct = correct || (len(chosen) == len(set) && containsSet(chosen, set))
	}
	if hit {
		m.PoolHits++
		if correct {
			m.CorrectInPool++
		}
	}
	if len(chosen) == 0 {
		return nil
	}
	wrong := r.Absent || (len(r.Allowed) > 0 && !correct)
	if q := item.Match.Quote; !q.Equivalent {
		wrong = wrong ||
			slices.ContainsFunc(chosen, func(id int64) bool { return slices.Contains(r.ForbiddenExact, id) })
	}
	if wrong || correct {
		m.Confirmed++
	}
	if wrong {
		m.Wrong++
	}
	if r.Absent {
		m.FalseOnAbsent++
	}
	return nil
}
func chosenIDs(item MatchedItem) []int64 {
	var chosen []int64
	if q := item.Match.Quote; q != nil {
		for _, c := range q.Components {
			chosen = append(chosen, c.ProductID)
		}
	}
	return chosen
}
func containsSet(pool, required []int64) bool {
	return !slices.ContainsFunc(required, func(id int64) bool { return !slices.Contains(pool, id) })
}
