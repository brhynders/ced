package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"

	"github.com/tidwall/jsonc"
)

// Settings come from <config>/settings.json; comments are allowed.
var settings = Settings{TabSize: 4}

type Settings struct {
	Theme        string // path of a VS Code theme file
	TabSize      int
	AutoClose    *bool // default true
	FormatOnSave bool
	// Pasted lines move to the indentation of their new place (default true);
	// FormatOnPaste also lets a language server format them.
	ReindentOnPaste *bool
	FormatOnPaste   bool
	SmoothScroll    bool  // glide instead of jumping three lines
	LSP             *bool // default true: run language servers found in PATH
	Servers         map[string]Server
	// Language ID -> command reading the file on stdin and writing the result
	// to stdout. "{file}" becomes the path. Overrides the built-in choice.
	Formatters map[string][]string
}

func loadSettings() error {
	data, err := os.ReadFile(configPath("settings.json"))
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal(jsonc.ToJSON(data), &settings)
	}
	if settings.TabSize < 1 || settings.TabSize > 16 {
		settings.TabSize = 4
	}
	return err
}
