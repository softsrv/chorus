package main

import (
	"errors"
	"fmt"
	"io/fs"

	"github.com/joho/godotenv"
)

// defaultEnvFile is read when ENV_FILE is unset. It is relative to the
// working directory and optional: a missing file is not an error, so
// deployments that configure the app purely through the environment (the
// production image ships no .env) need nothing extra.
const defaultEnvFile = ".env"

// withEnvFile layers a dotenv file under the process environment. The file
// is named by ENV_FILE (which must then exist) or defaults to .env in the
// working directory (which may be absent). A variable present in the process
// environment always wins over the file, even when it is set to "", so
// container or platform overrides apply unchanged. The process environment
// itself is not modified.
func withEnvFile(lookupenv func(string) (string, bool)) (func(string) string, error) {
	path, explicit := lookupenv("ENV_FILE")
	if path == "" {
		path, explicit = defaultEnvFile, false
	}

	fileVars, err := godotenv.Read(path)
	if err != nil {
		if !explicit && errors.Is(err, fs.ErrNotExist) {
			fileVars = nil
		} else {
			return nil, fmt.Errorf("read env file %s: %w", path, err)
		}
	}

	return func(key string) string {
		if v, ok := lookupenv(key); ok {
			return v
		}
		return fileVars[key]
	}, nil
}
