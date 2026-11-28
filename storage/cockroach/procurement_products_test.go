package cockroach

import (
	"encoding/json"
	"testing"

	"github.com/stretchr/testify/require"

	"git.limits.run/ksg/ai_forge/backend/entities"
)

func TestTenderProductState(t *testing.T) {
	root := entities.MatchState{Done: true, Output: json.RawMessage(`{"complete":true}`)}
	incomplete := entities.MatchState{Done: true, Output: json.RawMessage(`{"complete":false}`)}
	found := entities.MatchState{Unit: "1", Done: true,
		Output: json.RawMessage(`{"state":"matched","manualCheck":true}`),
	}
	missing := entities.MatchState{Unit: "1", Done: true,
		Output: json.RawMessage(`{"state":"no_match"}`),
	}
	review := entities.MatchState{Unit: "1", Done: true,
		Output: json.RawMessage(`{"state":"needs_data"}`),
	}
	unknown := entities.MatchState{Unit: "1", Done: true,
		Output: json.RawMessage(`{"state":"other"}`),
	}
	wait := entities.MatchState{Unit: "1"}
	failed := entities.MatchState{Unit: "1", Done: true, Reason: "matching_operation_failed"}
	for _, tc := range []struct {
		name string
		lots [][]entities.MatchState
		want string
	}{
		{"no lots", nil, "not_calculated"},
		{"matched with separate manual check", [][]entities.MatchState{{root, found}}, "found"},
		{"no match in every lot", [][]entities.MatchState{{root, missing}, {root, missing}}, "not_found"},
		{"mixed lots", [][]entities.MatchState{{root, found}, {root, missing}}, "review"},
		{"position needs data", [][]entities.MatchState{{root, review}}, "review"},
		{"pending lot overrides terminal outcomes", [][]entities.MatchState{{root, missing}, {root, wait}}, "not_calculated"},
		{"unavailable lot", [][]entities.MatchState{{root, missing}, nil}, "not_calculated"},
		{"incomplete extraction", [][]entities.MatchState{{incomplete, missing}}, "not_calculated"},
		{"no positions", [][]entities.MatchState{{root}}, "not_calculated"},
		{"failed position", [][]entities.MatchState{{root, failed}}, "not_calculated"},
		{"unknown position state", [][]entities.MatchState{{root, unknown}}, "not_calculated"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			require.Equal(t, tc.want, string(tenderProductState(tc.lots)))
		})
	}
}
