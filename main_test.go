package main

// Keep tests specific to homelabctl here. The go-cli scaffold supplies the
// starting point for scaffold_test.go.

import "testing"

// Removing a command from rootCmd can leave the package compiling.
func TestRootHasExpectedCommands(t *testing.T) {
	want := map[string]bool{
		"init": false, "render": false, "check": false,
		"update": false, "version": false, "completion": false, "vault": false,
	}
	for _, c := range rootCmd().Commands() {
		if _, ok := want[c.Name()]; ok {
			want[c.Name()] = true
		}
	}
	for name, found := range want {
		if !found {
			t.Errorf("root command is missing %q", name)
		}
	}
}

// Cobra normally creates completion during Execute. We need it earlier to
// register install.
func TestCompletionInstallIsWired(t *testing.T) {
	for _, c := range rootCmd().Commands() {
		if c.Name() != "completion" {
			continue
		}
		for _, sub := range c.Commands() {
			if sub.Name() == "install" {
				if sub.Flags().Lookup("file") == nil {
					t.Error("completion install has no --file flag")
				}
				return
			}
		}
		t.Fatal("completion has no install subcommand")
	}
	t.Fatal("no completion command on root")
}
