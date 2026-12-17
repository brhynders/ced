package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

var prettier = []string{"prettier", "--stdin-filepath", "{file}"}

// Candidates per language; the first one installed is used.
var builtinFormatters = map[string][][]string{
	"html": {prettier}, "css": {prettier}, "scss": {prettier}, "less": {prettier},
	"javascript": {prettier}, "javascriptreact": {prettier}, "typescript": {prettier}, "typescriptreact": {prettier},
	"json": {prettier}, "jsonc": {prettier}, "yaml": {prettier}, "markdown": {prettier}, "vue": {prettier},
	"graphql": {prettier}, "handlebars": {prettier},
	"go":          {{"goimports"}, {"gofmt"}},
	"c":           {{"clang-format", "--assume-filename={file}"}},
	"cpp":         {{"clang-format", "--assume-filename={file}"}},
	"python":      {{"ruff", "format", "--stdin-filename", "{file}", "-"}, {"black", "-q", "--stdin-filename", "{file}", "-"}},
	"rust":        {{"rustfmt", "--emit", "stdout"}},
	"shellscript": {{"shfmt", "-filename", "{file}"}},
	"zig":         {{"zig", "fmt", "--stdin"}},
	"terraform":   {{"terraform", "fmt", "-"}},
}

// formattersOf lists the commands to consider for a language. Its own folder
// decides first, then settings.json, then the built-in table.
func formattersOf(l *Language) [][]string {
	if l.Formatter != nil {
		return l.Formatter
	}
	for _, id := range []string{l.ID, l.Base} {
		if c := settings.Formatters[id]; len(c) > 0 {
			return [][]string{c}
		}
		if c := builtinFormatters[id]; c != nil {
			return c
		}
	}
	return nil
}

// formatterFor returns the command line for a file, or an explanation.
func formatterFor(l *Language, file string) ([]string, error) {
	candidates := formattersOf(l)
	var names []string
	for _, c := range candidates {
		bin := findTool(c[0], filepath.Dir(file))
		if bin == "" {
			names = append(names, c[0])
			continue
		}
		args := []string{bin}
		for _, a := range c[1:] {
			args = append(args, strings.ReplaceAll(a, "{file}", file))
		}
		return args, nil
	}
	if names == nil {
		return nil, fmt.Errorf("no formatter for %s files", l.Name)
	}
	return nil, fmt.Errorf("%s is not installed", strings.Join(names, " or "))
}

// findTool prefers a project's own copy in node_modules over PATH.
func findTool(name, dir string) string {
	for {
		p := filepath.Join(dir, "node_modules", ".bin", name)
		if st, err := os.Stat(p); err == nil && !st.IsDir() {
			return p
		}
		up := filepath.Dir(dir)
		if up == dir {
			break
		}
		dir = up
	}
	p, _ := exec.LookPath(name)
	return p
}

func runFormatter(argv []string, dir, text string) (string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, argv[0], argv[1:]...)
	cmd.Dir = dir
	cmd.Stdin = strings.NewReader(text)
	var out, errs bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errs
	err := cmd.Run()
	if ctx.Err() != nil {
		return "", errors.New("timed out")
	}
	if err != nil {
		msg, _, _ := strings.Cut(strings.TrimSpace(errs.String()), "\n")
		if msg == "" {
			msg = err.Error()
		}
		return "", errors.New(msg)
	}
	if out.Len() == 0 && strings.TrimSpace(text) != "" {
		return "", errors.New("formatter returned nothing")
	}
	return out.String(), nil
}
