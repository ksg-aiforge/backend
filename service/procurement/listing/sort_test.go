package listing

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestTextSortKeyRussianLooseNumericAndScriptOrder(t *testing.T) {
	t.Parallel()

	ordered := []string{"2", "10", "Ёж", "Яндекс", "Astra", "Pro2", "Pro10", "_"}
	for i := 1; i < len(ordered); i++ {
		require.Negative(t, bytes.Compare(TextSortKey(ordered[i-1]), TextSortKey(ordered[i])),
			"%q must sort before %q", ordered[i-1], ordered[i])
	}
	require.Zero(t, bytes.Compare(TextSortKey("Ёж"), TextSortKey("еж")))
}

func TestSourcePresentation(t *testing.T) {
	t.Parallel()

	require.Equal(t, "click", SourceValue("clickmarket"))
	require.Equal(t, "sber", SourceValue("sberb2b"))
	require.Equal(t, "b2bcenter", SourceValue("b2bcenter"))
	require.Equal(t, "B2B-Center", SourceLabel("b2bcenter"))
}
