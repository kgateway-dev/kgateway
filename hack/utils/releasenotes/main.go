// Command releasenotes generates kgateway release notes from merged PR
// descriptions, and checks that a PR description has what they need.
//
//	releasenotes generate -p <previous tag> [-c <current ref>] [-r owner/repo] [-o file]
//	releasenotes check
//
// generate reads the commits in previous..current, fetches every PR they
// reference, and files each PR's release-note block under a section chosen by
// its /kind lines (kind/* labels are a fallback). It needs GITHUB_TOKEN, and
// reads the API root from GITHUB_API_URL (default https://api.github.com).
//
// check validates the PR description in the PR_BODY environment variable, as
// the Labeler workflow does on every PR, and exits 1 listing every problem.
//
// The package imports only the standard library, so `go run` needs no module
// downloads.
package main

import (
	"context"
	"flag"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

func main() {
	if len(os.Args) < 2 {
		usage()
		os.Exit(2)
	}
	switch os.Args[1] {
	case "generate":
		os.Exit(runGenerate(os.Args[2:]))
	case "check":
		os.Exit(runCheck())
	case "-h", "--help", "help":
		usage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command %q\n", os.Args[1])
		usage()
		os.Exit(2)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: releasenotes generate -p <previous tag> [-c <current ref>] [-r owner/repo] [-o file]")
	fmt.Fprintln(os.Stderr, "       PR_BODY=... releasenotes check")
}

func runGenerate(args []string) int {
	fs := flag.NewFlagSet("generate", flag.ContinueOnError)
	previous := fs.String("p", "", "previous release tag (required)")
	current := fs.String("c", "HEAD", "current release tag or ref")
	repo := fs.String("r", "kgateway-dev/kgateway", "GitHub repository as owner/repo")
	outputDir := os.Getenv("OUTPUT_DIR")
	if outputDir == "" {
		outputDir = "_output"
	}
	output := fs.String("o", filepath.Join(outputDir, "RELEASE_NOTES.md"), "output file")
	if err := fs.Parse(args); err != nil {
		return 2
	}
	if *previous == "" {
		fmt.Fprintln(os.Stderr, "error: -p <previous tag> is required")
		return 2
	}
	token := os.Getenv("GITHUB_TOKEN")
	if token == "" {
		fmt.Fprintln(os.Stderr, "error: GITHUB_TOKEN is required")
		return 2
	}
	owner, name, ok := strings.Cut(*repo, "/")
	if !ok || owner == "" || name == "" {
		fmt.Fprintf(os.Stderr, "error: -r %q is not owner/repo\n", *repo)
		return 2
	}
	apiURL := os.Getenv("GITHUB_API_URL")
	if apiURL == "" {
		apiURL = "https://api.github.com"
	}

	ctx := context.Background()
	log, err := gitLog(ctx, *previous, *current)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	gh := githubClient{http: &http.Client{Timeout: 30 * time.Second}, baseURL: apiURL, token: token, owner: owner, repo: name}
	notes, err := generateNotes(ctx, gh, *previous, log, os.Stdout)
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	// The output path is whatever the person or workflow running this chose.
	if err := os.MkdirAll(filepath.Dir(*output), 0o750); err != nil { //nolint:gosec // see above
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	if err := os.WriteFile(*output, []byte(notes), 0o600); err != nil { //nolint:gosec // see above
		fmt.Fprintln(os.Stderr, "error:", err)
		return 1
	}
	fmt.Printf("Release notes have been generated in %s\n", *output)
	return 0
}

func runCheck() int {
	body, ok := os.LookupEnv("PR_BODY")
	if !ok {
		fmt.Fprintln(os.Stderr, "PR_BODY is not set")
		return 2
	}
	problems := checkPRBody(body)
	for _, p := range problems {
		if os.Getenv("GITHUB_ACTIONS") == "true" {
			fmt.Printf("::error title=PR description::%s\n", p)
		} else {
			fmt.Fprintln(os.Stderr, "ERROR:", p)
		}
	}
	if len(problems) > 0 {
		return 1
	}
	fmt.Println("PR description OK: it has a Description section, a supported /kind and a release-note block.")
	return 0
}
