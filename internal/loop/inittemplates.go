package loop

import (
	"embed"
	"strings"
)

// loopTemplates holds the templates/loop/ tree copied into the Go package so the binary is self-contained.
//
//go:embed templates/loop/*.tmpl
var loopTemplates embed.FS

// loopVars are the {{TOKEN}} substitutions init applies to every template, mirroring the bash `render()` sed pipeline exactly (same tokens, same values).
type loopVars struct {
	Name       string // {{NAME}}
	Label      string // {{LABEL}}
	Target     string // {{TARGET}}
	Branch     string // {{BRANCH}}
	Source     string // {{SOURCE}}
	Docs       string // {{DOCS}}
	SourceLine string // {{SOURCE_LINE}}
}

// loopReplacer builds the ordered replacer matching the bash sed `-e` list. The substitutions are plain literal string replacements (like sed's `s|A|B|g`), and none of the {{TOKENS}} is a substring of another once the `{{`/`}}` delimiters are included, so order does not change the result — we keep the bash order anyway for parity.
func (v loopVars) replacer() *strings.Replacer {
	return strings.NewReplacer(
		"{{NAME}}", v.Name,
		"{{LABEL}}", v.Label,
		"{{TARGET}}", v.Target,
		"{{BRANCH}}", v.Branch,
		"{{SOURCE}}", v.Source,
		"{{DOCS}}", v.Docs,
		"{{SOURCE_LINE}}", v.SourceLine,
	)
}

// render reads templates/loop/<name> and returns it with every {{TOKEN}} substituted, the Go mirror of the bash `render "$TPL/<name>"`.
func (v loopVars) render(name string) (string, error) {
	raw, err := loopTemplates.ReadFile("templates/loop/" + name)
	if err != nil {
		return "", err
	}
	return v.replacer().Replace(string(raw)), nil
}
