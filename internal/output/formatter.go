// Package output provides formatters for analysis results.
package output

import (
	"fmt"
	"io"

	"github.com/vertti/ci-snitch/internal/analyze"
)

// Formatter writes analysis results to a writer.
type Formatter interface {
	Format(w io.Writer, result *analyze.AnalysisResult) error
}

// Options controls formatter behavior.
type Options struct {
	Verbose       bool
	RawOutputPath string // if set, write full JSON to this file instead of embedding
}

const (
	formatTable    = "table"
	formatJSON     = "json"
	formatMarkdown = "markdown"
)

// Get returns a formatter by name. Supported: "json", "table", "markdown"/"md", "llm".
// Returns the formatter and true if the name was recognized, or the table
// formatter and false for unknown names.
func Get(name string, opts Options) (Formatter, bool) {
	switch name {
	case formatJSON:
		return JSONFormatter{}, true
	case formatMarkdown, "md":
		return MarkdownFormatter{Verbose: opts.Verbose}, true
	case "llm":
		return LLMFormatter{RawOutputPath: opts.RawOutputPath}, true
	case formatTable:
		return TableFormatter{Verbose: opts.Verbose}, true
	default:
		return TableFormatter{Verbose: opts.Verbose}, false
	}
}

// stickyErrWriter remembers the first write error. The formatters make many
// unchecked writes; this is how Format still learns the report was cut short.
type stickyErrWriter struct {
	w   io.Writer
	err error
}

func (s *stickyErrWriter) Write(p []byte) (int, error) {
	if s.err != nil {
		return 0, s.err
	}
	n, err := s.w.Write(p)
	s.err = err
	return n, err
}

func (s *stickyErrWriter) Err() error {
	if s.err == nil {
		return nil
	}
	return fmt.Errorf("write report: %w", s.err)
}
