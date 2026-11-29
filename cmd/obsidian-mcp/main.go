package main

import (
	"flag"
	"fmt"
	"os"

	"github.com/the-leumas/obsidian-mcp/internal/mcp"
	"github.com/the-leumas/obsidian-mcp/internal/vault"
)

func main() {
	vaultFlag := flag.String("vault", os.Getenv("OBSIDIAN_VAULT_PATH"), "Path to the Obsidian vault directory (or set OBSIDIAN_VAULT_PATH)")
	dailyFolder := flag.String("daily-folder", os.Getenv("OBSIDIAN_DAILY_FOLDER"), "Optional vault-relative folder for daily notes (e.g. Daily)")
	dailyFormat := flag.String("daily-format", os.Getenv("OBSIDIAN_DAILY_FORMAT"), "Optional Go date format for daily note filenames (default 2006-01-02)")
	flag.Parse()

	if *vaultFlag == "" && flag.NArg() > 0 {
		*vaultFlag = flag.Arg(0)
	}
	if *vaultFlag == "" {
		fmt.Fprintln(os.Stderr, "obsidian-mcp: --vault or OBSIDIAN_VAULT_PATH is required")
		os.Exit(2)
	}

	v, err := vault.New(*vaultFlag, vault.Options{
		DailyFolder: *dailyFolder,
		DailyFormat: *dailyFormat,
	})
	if err != nil {
		fmt.Fprintf(os.Stderr, "obsidian-mcp: %v\n", err)
		os.Exit(1)
	}

	srv := mcp.NewServer(v, os.Stdout)
	if err := srv.Serve(os.Stdin); err != nil {
		fmt.Fprintf(os.Stderr, "obsidian-mcp: serve error: %v\n", err)
		os.Exit(1)
	}
}
