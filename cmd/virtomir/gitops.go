package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"strings"
)

// Machines from YAML files: the server compares, this only reads files and shows.

type filePlan struct {
	ID    string `json:"id"`
	Steps []struct {
		Kind    string                             `json:"kind"`
		Name    string                             `json:"name"`
		Host    string                             `json:"host"`
		Action  string                             `json:"action"`
		Changes []struct{ Field, From, To string } `json:"changes"`
		Notes   []string                           `json:"notes"`
		File    string                             `json:"file"`
		Line    int                                `json:"line"`
	} `json:"steps"`
	Problems []string `json:"problems"`
}

func (p filePlan) todo() (n int) {
	for _, s := range p.Steps {
		if s.Action == "create" || s.Action == "change" {
			n++
		}
	}
	return n
}

// yamlFiles reads one file, or those of a folder and its subfolders.
func (a *app) yamlFiles(from string) (map[string]string, error) {
	out := map[string]string{}
	if from == "-" {
		raw, err := io.ReadAll(a.in)
		out["standard input"] = string(raw)
		return out, err
	}
	st, err := os.Stat(from)
	if err != nil {
		return nil, err
	}
	if !st.IsDir() {
		raw, err := os.ReadFile(from)
		out[filepath.ToSlash(from)] = string(raw)
		return out, err
	}
	err = filepath.WalkDir(from, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != from && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(p))
		if !d.Type().IsRegular() || strings.HasPrefix(d.Name(), ".") || ext != ".yaml" && ext != ".yml" {
			return nil
		}
		raw, err := os.ReadFile(p)
		out[filepath.ToSlash(p)] = string(raw)
		return err
	})
	if err == nil && len(out) == 0 {
		err = fmt.Errorf("%s has no .yaml files", from)
	}
	return out, err
}

func (a *app) filesPlan(ctx context.Context, c *Client, name string, args []string, yes *bool) (map[string]string, filePlan, error) {
	var p filePlan
	use := "Usage: virtomir " + name + " -f FILE|FOLDER"
	fset := flag.NewFlagSet(name, flag.ContinueOnError)
	fset.Usage = func() { fmt.Fprintln(a.err, use); fset.PrintDefaults() }
	from := fset.String("f", "", "a YAML `file`, a folder of them, or - for standard input")
	if yes != nil {
		fset.BoolVar(yes, "yes", false, "do not ask")
	}
	rest, err := a.flags(fset, args)
	if err != nil {
		return nil, p, err
	}
	if *from == "" || len(rest) > 0 {
		return nil, p, usagef("%s", use)
	}
	files, err := a.yamlFiles(*from)
	if err != nil {
		return nil, p, err
	}
	err = c.call(ctx, http.MethodPost, "/gitops/plan", map[string]any{"files": files}, &p)
	return files, p, err
}

func (a *app) showPlan(p filePlan) error {
	return a.print(p, func(w io.Writer) {
		for _, s := range p.Steps {
			if s.Action == "same" && len(s.Notes) == 0 {
				continue
			}
			fmt.Fprintf(w, "%s\t%s %s\t%s\n", s.Action, strings.ToLower(s.Kind), s.Name, s.Host)
			for _, d := range s.Changes {
				if d.From == "" {
					fmt.Fprintf(w, "\t  %s\t%s\n", d.Field, d.To)
				} else {
					fmt.Fprintf(w, "\t  %s\t%s -> %s\n", d.Field, d.From, d.To)
				}
			}
			for _, n := range s.Notes {
				fmt.Fprintf(w, "\t  note: %s\n", n)
			}
		}
		for _, s := range p.Problems {
			fmt.Fprintf(w, "mistake\t%s\n", s)
		}
		if p.todo() == 0 && len(p.Problems) == 0 {
			fmt.Fprintln(w, "Nothing to do.")
		}
	})
}

var errMistakes = errors.New("the files have mistakes; nothing is done")

func (a *app) plan(ctx context.Context, c *Client, args []string) error {
	_, p, err := a.filesPlan(ctx, c, "plan", args, nil)
	if err != nil {
		return err
	}
	if err := a.showPlan(p); err != nil {
		return err
	}
	if len(p.Problems) > 0 {
		return errMistakes
	}
	return nil
}

func (a *app) apply(ctx context.Context, c *Client, args []string) error {
	var yes bool
	files, p, err := a.filesPlan(ctx, c, "apply", args, &yes)
	if err != nil {
		return err
	}
	if err := a.showPlan(p); err != nil {
		return err
	}
	if len(p.Problems) > 0 {
		return errMistakes
	}
	n := p.todo()
	if n == 0 {
		return nil
	}
	if err := a.confirm(yes, "Make or change %d machines and networks?", n); err != nil {
		return err
	}
	var j Job
	if err := c.call(ctx, http.MethodPost, "/gitops/apply", map[string]any{"files": files, "plan": p.ID}, &j); err != nil {
		return err
	}
	if _, err = c.wait(ctx, Member{}, j, func(s string) { a.say("%s", s) }); err != nil {
		return err
	}
	a.say("Done.")
	return nil
}
