package jira

import (
	"errors"
	"os"
	"path/filepath"
)

// ProviderFromHome builds the provider from the auth file under
// <home>/.aiman when it loads: requests then go to the file's base URL with
// its email and token, while cfg still gives the issue statuses and the
// acceptance field. With no file the provider uses cfg as NewProvider does.
// A file that does not load also falls back to cfg and returns its error,
// which never holds a token.
func ProviderFromHome(home string, cfg Config) (*Provider, error) {
	a, err := LoadAuth(AuthPath(filepath.Join(home, ".aiman")))
	if errors.Is(err, os.ErrNotExist) {
		return NewProvider(cfg), nil
	}
	if err != nil {
		return NewProvider(cfg), err
	}
	cfg.URL = a.BaseURL()
	cfg.Email = a.Email
	cfg.APIToken = a.Token
	return NewProvider(cfg), nil
}
