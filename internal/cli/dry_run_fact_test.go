package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"testing"
)

func TestIsDryRunFact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "main.yml")
	content := `tasks:
  - name: dry-run fact
    assert:
      that:
        - facts.is_dry_run == %s
`
	for _, tt := range []struct {
		name string
		want string
		args []string
	}{
		{name: "default", want: "true"},
		{name: "apply", want: "false", args: []string{"--apply"}},
	} {
		t.Run(tt.name, func(t *testing.T) {
			if err := os.WriteFile(path, []byte(fmt.Sprintf(content, tt.want)), 0o600); err != nil {
				t.Fatal(err)
			}
			cmd, err := newRootCommand()
			if err != nil {
				t.Fatal(err)
			}
			var output bytes.Buffer
			cmd.SetOut(&output)
			cmd.SetErr(&output)
			cmd.SetArgs(append([]string{"--playbook", path}, tt.args...))
			if err := cmd.Execute(); err != nil {
				t.Fatalf("Execute: %v\n%s", err, output.String())
			}
		})
	}
}
