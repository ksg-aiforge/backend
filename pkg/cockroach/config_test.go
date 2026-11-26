package cockroach

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/stretchr/testify/require"
)

func TestConnectionConfigUsesCredentialFiles(t *testing.T) {
	dir := t.TempDir()
	userFile := filepath.Join(dir, "username")
	passwordFile := filepath.Join(dir, "password")
	password := " @:/?#%\n "
	require.NoError(t, os.WriteFile(userFile, []byte("deploy_user"), 0o600))
	require.NoError(t, os.WriteFile(passwordFile, []byte(password), 0o600))

	config := Config{
		Host:         "localhost",
		Port:         26257,
		User:         "local",
		UserFile:     userFile,
		PasswordFile: passwordFile,
		Database:     "ai_forge",
		SSLMode:      "disable",
	}
	got, err := config.connectionConfig()
	require.NoError(t, err)
	require.Equal(t, "deploy_user", got.User)
	require.Equal(t, password, got.Password)
	require.Equal(t, "ai_forge", got.Database)

	config.UserFile = filepath.Join(dir, "missing")
	_, err = config.connectionConfig()
	require.ErrorContains(t, err, "reading CockroachDB user file")
	require.NotContains(t, err.Error(), password)
}
