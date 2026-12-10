package main

import (
	"bytes"
	"errors"
	"flag"
	"testing"
)

func TestParseCLIOptions(t *testing.T) {
	cases := []struct {
		name      string
		args      []string
		wantClean bool
		wantOnly  bool
		wantErr   error
		anyErr    bool
	}{
		{name: "empty", args: nil},
		{name: "clean double dash", args: []string{"--clean"}, wantClean: true},
		{name: "clean single dash", args: []string{"-clean"}, wantClean: true},
		{name: "reset double dash", args: []string{"--reset"}, wantClean: true},
		{name: "reset subcommand", args: []string{"reset"}, wantClean: true},
		{name: "clean subcommand", args: []string{"clean"}, wantClean: true},
		{name: "logout double dash", args: []string{"--logout"}, wantOnly: true},
		{name: "clean-only", args: []string{"--clean-only"}, wantOnly: true},
		{name: "reset-only", args: []string{"--reset-only"}, wantOnly: true},
		{name: "logout subcommand", args: []string{"logout"}, wantOnly: true},
		{name: "help", args: []string{"--help"}, wantErr: flag.ErrHelp},
		{name: "unknown flag", args: []string{"--unknown"}, anyErr: true},
		{name: "unexpected positional arg", args: []string{"foo", "bar"}, anyErr: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var buf bytes.Buffer
			got, err := parseCLIOptions(tc.args, &buf)
			if tc.wantErr != nil {
				if !errors.Is(err, tc.wantErr) {
					t.Fatalf("expected error %v, got %v", tc.wantErr, err)
				}
				return
			}
			if tc.anyErr {
				if err == nil {
					t.Fatalf("expected error, got nil (opts=%+v)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got.clean != tc.wantClean || got.cleanOnly != tc.wantOnly {
				t.Fatalf("got %+v, want clean=%v cleanOnly=%v", got, tc.wantClean, tc.wantOnly)
			}
		})
	}
}
