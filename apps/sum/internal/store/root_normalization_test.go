package store

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestApprovedSkillRootMatchesEquivalentProjectPath(t *testing.T) {
	ctx := context.Background()
	root := t.TempDir()
	s, err := Open(seedMigratedDatabase(t, filepath.Join(t.TempDir(), "thread.db")))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	project, err := s.SaveProject(ctx, "work", "project-1", "build", root+"/.", 0)
	if err != nil {
		t.Fatal(err)
	}
	if project.Root != root {
		t.Fatalf("project root %q", project.Root)
	}
	source, err := s.SaveSkillSource(ctx, "work", "skill-1", "review", root+"/", "skills/review.md", 0)
	if err != nil {
		t.Fatal(err)
	}
	if source.Root != root {
		t.Fatalf("skill root %q", source.Root)
	}
}

func TestUnresolvedWriterMatchesSymlinkedCheckout(t *testing.T) {
	for _, test := range []struct {
		name      string
		storeReal bool
	}{
		{name: "stored symlink queried real", storeReal: false},
		{name: "stored real queried symlink", storeReal: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			realCheckout, linkedCheckout := symlinkedCheckoutPair(t)
			stored, queried := linkedCheckout, realCheckout
			if test.storeReal {
				stored, queried = realCheckout, linkedCheckout
			}
			s := openWork(t)
			task, err := s.CreateTask(ctx, "work", "create", "Launch", "on-request", 1700000000000)
			if err != nil {
				t.Fatal(err)
			}
			task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1700000000000)
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: stored})
			if err != nil {
				t.Fatal(err)
			}
			unresolved, err := s.UnresolvedWriter(ctx, queried)
			if err != nil || !unresolved {
				t.Fatalf("symlinked unresolved writer: unresolved=%t err=%v stored=%q queried=%q", unresolved, err, stored, queried)
			}
		})
	}
}

func TestCheckoutComparisonsResolveSymlinks(t *testing.T) {
	for _, test := range []struct {
		name      string
		storeReal bool
	}{
		{name: "stored symlink queried real", storeReal: false},
		{name: "stored real queried symlink", storeReal: true},
	} {
		t.Run(test.name, func(t *testing.T) {
			ctx := context.Background()
			realCheckout, linkedCheckout := symlinkedCheckoutPair(t)
			stored, queried := linkedCheckout, realCheckout
			if test.storeReal {
				stored, queried = realCheckout, linkedCheckout
			}
			s := openWork(t)
			task, err := s.CreateTask(ctx, "work", "create", "Admission", "on-request", 1700000000000)
			if err != nil {
				t.Fatal(err)
			}
			task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1700000000000)
			if err != nil {
				t.Fatal(err)
			}
			attempt, err := json.Marshal(map[string]string{"checkout": stored})
			if err != nil {
				t.Fatal(err)
			}
			_, err = s.SaveSelection(ctx, "work", task.ID, Selection{Role: "worker", State: "completed", HelperState: "completed", Coordination: "coord", ReservationID: "rsv", ReservationState: "reserved", AdmissionAttempt: string(attempt), Text: "Reserved checkout"})
			if err != nil {
				t.Fatal(err)
			}
			enrolled, err := s.EnrolledCoordination(ctx, queried)
			if err != nil || enrolled != "coord" {
				t.Fatalf("symlinked enrollment: enrolled=%q err=%v stored=%q queried=%q", enrolled, err, stored, queried)
			}
			holding, err := s.CheckoutHolding(ctx, queried)
			if err != nil || !holding {
				t.Fatalf("symlinked checkout holding: holding=%t err=%v stored=%q queried=%q", holding, err, stored, queried)
			}
		})
	}
}

func TestCanonicalCheckoutPathResolvesSymlinkBeforeParentTraversal(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "a")
	target := filepath.Join(parent, "b")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	resolvedParent := filepath.Dir(resolvedTarget)
	victim := filepath.Join(resolvedParent, "victim")
	if err = os.Mkdir(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelatedVictim := filepath.Join(base, "victim")
	if err = os.Mkdir(unrelatedVictim, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err = os.Symlink(resolvedTarget, link); err != nil {
		t.Fatal(err)
	}
	spelling := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "victim"
	if !sameCheckoutPath(spelling, victim) {
		t.Fatalf("symlink parent spelling %q did not match resolved victim %q", spelling, victim)
	}
	if sameCheckoutPath(spelling, unrelatedVictim) {
		t.Fatalf("symlink parent spelling %q matched unrelated lexical victim %q", spelling, unrelatedVictim)
	}
	if !pathWithin(spelling, resolvedParent) {
		t.Fatalf("symlink parent spelling %q was not within resolved parent %q", spelling, resolvedParent)
	}
	if pathWithin(spelling, unrelatedVictim) {
		t.Fatalf("symlink parent spelling %q was within unrelated victim %q", spelling, unrelatedVictim)
	}
}

func TestCanonicalCheckoutPathResolvesSymlinkBeforeMissingParentLeaf(t *testing.T) {
	base := t.TempDir()
	parent := filepath.Join(base, "a")
	target := filepath.Join(parent, "b")
	if err := os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	resolvedTarget, err := filepath.EvalSymlinks(target)
	if err != nil {
		t.Fatal(err)
	}
	resolvedParent := filepath.Dir(resolvedTarget)
	link := filepath.Join(base, "link")
	if err = os.Symlink(resolvedTarget, link); err != nil {
		t.Fatal(err)
	}
	spelling := link + string(filepath.Separator) + ".." + string(filepath.Separator) + "missing"
	expected := filepath.Join(resolvedParent, "missing")
	if got := canonicalCheckoutPath(spelling); got != expected {
		t.Fatalf("canonicalCheckoutPath(%q) = %q, want %q", spelling, got, expected)
	}
	if !pathWithin(spelling, resolvedParent) {
		t.Fatalf("missing symlink parent spelling %q was not within resolved parent %q", spelling, resolvedParent)
	}
	unrelatedRoot := filepath.Join(base, "unrelated")
	if pathWithin(spelling, unrelatedRoot) {
		t.Fatalf("missing symlink parent spelling %q was within unrelated root %q", spelling, unrelatedRoot)
	}
}

func TestCanonicalCheckoutPathResumesSymlinkResolutionAfterUnresolvedParent(t *testing.T) {
	base := t.TempDir()
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(resolvedBase, "a", "b")
	if err = os.MkdirAll(target, 0o700); err != nil {
		t.Fatal(err)
	}
	victim := filepath.Join(resolvedBase, "a", "victim")
	if err = os.Mkdir(victim, 0o700); err != nil {
		t.Fatal(err)
	}
	unrelatedVictim := filepath.Join(resolvedBase, "victim")
	if err = os.Mkdir(unrelatedVictim, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(resolvedBase, "link")
	if err = os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	separator := string(filepath.Separator)

	traversal := base + separator + "no_such" + separator + ".." + separator + "link" + separator + ".." + separator + "victim"
	if !sameCheckoutPath(traversal, victim) {
		t.Fatalf("unresolved parent traversal %q did not match resolved victim %q", traversal, victim)
	}
	if sameCheckoutPath(traversal, unrelatedVictim) {
		t.Fatalf("unresolved parent traversal %q matched unrelated lexical victim %q", traversal, unrelatedVictim)
	}

	linkSpelling := base + separator + "no_such" + separator + ".." + separator + "link"
	if !sameCheckoutPath(linkSpelling, target) {
		t.Fatalf("unresolved parent link spelling %q did not match target %q", linkSpelling, target)
	}

	missingInsideLink := link + separator + "no_such" + separator + ".." + separator + ".." + separator + "victim"
	if !sameCheckoutPath(missingInsideLink, victim) {
		t.Fatalf("missing child below link spelling %q did not match resolved victim %q", missingInsideLink, victim)
	}

	missingChild := base + separator + "no_such" + separator + "child" + separator + ".." + separator + "other"
	expected := filepath.Join(resolvedBase, "no_such", "other")
	if got := canonicalCheckoutPath(missingChild); got != expected {
		t.Fatalf("canonicalCheckoutPath(%q) = %q, want %q", missingChild, got, expected)
	}
}

func TestCanonicalCheckoutPathPreservesTrailingWhitespace(t *testing.T) {
	base := t.TempDir()
	resolvedBase, err := filepath.EvalSymlinks(base)
	if err != nil {
		t.Fatal(err)
	}
	trailing := filepath.Join(resolvedBase, "trail ")
	if err = os.Mkdir(trailing, 0o700); err != nil {
		t.Fatal(err)
	}
	spelling := base + string(filepath.Separator) + "trail "
	if sameCheckoutPath(spelling, filepath.Join(resolvedBase, "trail")) {
		t.Fatalf("trailing-space path %q matched distinct trimmed path", spelling)
	}
	if !sameCheckoutPath(spelling, trailing) {
		t.Fatalf("trailing-space path %q did not match real directory %q", spelling, trailing)
	}
}

func TestUnresolvedWriterMatchesMissingChildBelowSymlinkedCheckout(t *testing.T) {
	ctx := context.Background()
	realCheckout, linkedCheckout := symlinkedCheckoutPair(t)
	stored := filepath.Join(linkedCheckout, "missing")
	s := openWork(t)
	task, err := s.CreateTask(ctx, "work", "create", "Launch", "on-request", 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	task, err = startStoreTaskForTest(s, ctx, "work", task.ID, 1700000000000)
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.BeginLaunch(ctx, "work", task.ID, LaunchSpec{Profile: "pin", Harness: "grok", Argv: []string{"grok"}, Parentage: "no_parent", Cwd: stored})
	if err != nil {
		t.Fatal(err)
	}
	unresolved, err := s.UnresolvedWriter(ctx, realCheckout)
	if err != nil || !unresolved {
		t.Fatalf("missing child below symlinked checkout: unresolved=%t err=%v stored=%q queried=%q", unresolved, err, stored, realCheckout)
	}
}

func TestSameCheckoutPathRejectsEmptyInputs(t *testing.T) {
	for _, test := range []struct {
		name  string
		left  string
		right string
	}{
		{name: "both empty", left: "", right: ""},
		{name: "empty left", left: "", right: "."},
		{name: "empty right", left: ".", right: ""},
		{name: "whitespace left", left: " \t", right: "."},
	} {
		t.Run(test.name, func(t *testing.T) {
			if sameCheckoutPath(test.left, test.right) {
				t.Fatalf("sameCheckoutPath(%q, %q) matched", test.left, test.right)
			}
		})
	}
}

func symlinkedCheckoutPair(t *testing.T) (string, string) {
	t.Helper()
	base := t.TempDir()
	checkout := filepath.Join(base, "checkout")
	if err := os.Mkdir(checkout, 0o700); err != nil {
		t.Fatal(err)
	}
	realCheckout, err := filepath.EvalSymlinks(checkout)
	if err != nil {
		t.Fatal(err)
	}
	linkedCheckout := filepath.Join(base, "linked-checkout")
	if err = os.Symlink(realCheckout, linkedCheckout); err != nil {
		t.Fatal(err)
	}
	return realCheckout, linkedCheckout
}
