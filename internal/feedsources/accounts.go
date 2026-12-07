package feedsources

import (
	"errors"
	"fmt"
	"os"

	"gopkg.in/yaml.v3"
)

// AccountsFile holds accounts that are not in serve's config: extra JIRA
// sites. No RPC or CLI output prints a Token.
type AccountsFile struct {
	Jira []JiraAccount `yaml:"jira,omitempty"`
}

// JiraAccount is one JIRA Cloud site a jira subscription may name.
type JiraAccount struct {
	Name  string `yaml:"name"`
	URL   string `yaml:"url"`
	Email string `yaml:"email"`
	Token string `yaml:"token"`
}

// LoadAccounts reads ~/.aiman/feed-accounts.yaml under home; a missing file
// is the zero value.
func LoadAccounts(home string) (AccountsFile, error) {
	var a AccountsFile
	path := AccountsPath(home)
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return a, nil
	}
	if err != nil {
		return a, err
	}
	if err := yaml.Unmarshal(data, &a); err != nil {
		return AccountsFile{}, fmt.Errorf("%s: %w", path, err)
	}
	return a, nil
}
