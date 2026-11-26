package s3

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestCredentialFileOverridesInlineValue(t *testing.T) {
	path := filepath.Join(t.TempDir(), "secret")
	secret := " value/@+%\n"
	require.NoError(t, os.WriteFile(path, []byte(secret), 0o600))

	resolved, err := keyFromFile("inline", path)
	require.NoError(t, err)
	require.Equal(t, secret, resolved)
	resolved, err = keyFromFile("inline", "")
	require.NoError(t, err)
	require.Equal(t, "inline", resolved)

	_, err = keyFromFile("", path+".missing")
	require.ErrorContains(t, err, "reading credential file")
	require.NotContains(t, err.Error(), secret)
}
