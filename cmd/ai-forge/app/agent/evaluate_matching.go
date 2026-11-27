package agent

import (
	"encoding/json"
	"errors"
	"os"

	"github.com/spf13/cobra"

	"git.limits.run/ksg/ai_forge/backend/manager/procurement"
)

func evaluateMatchingCommand() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "evaluate-matching MANIFEST RESULT",
		Short: "Score a saved matching-result JSON against adjudicated rows",
		Args:  cobra.ExactArgs(2),
		RunE: func(cmd *cobra.Command, args []string) error {
			var truth struct {
				Cases []procurement.EvaluationRow `json:"cases"`
			}
			var result procurement.MatchingResult
			if err := readEvaluationJSON(args[0], &truth); err != nil {
				return err
			}
			if err := readEvaluationJSON(args[1], &result); err != nil {
				return err
			}
			var rows []procurement.EvaluationRow
			for _, r := range truth.Cases {
				if r.Source == result.Key.Source && r.ExternalID == result.Key.ExternalID && r.Lot == result.Lot {
					rows = append(rows, r)
				}
			}
			if len(rows) == 0 {
				return errors.New("no labels for this procurement and lot")
			}
			metrics, err := procurement.MeasureMatching(rows, result)
			if err != nil {
				return err
			}
			if err = json.NewEncoder(cmd.OutOrStdout()).Encode(metrics); err != nil {
				return err
			}
			if metrics.Wrong > 0 || metrics.MissingRows > 0 || metrics.PoolHits < metrics.KnownPositive ||
				metrics.CorrectInPool < metrics.PoolHits {

				return errors.New("matching control cases failed")
			}
			return nil
		},
	}
	return cmd
}

func readEvaluationJSON(path string, target any) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	dec := json.NewDecoder(f)
	dec.DisallowUnknownFields()
	return dec.Decode(target)
}
