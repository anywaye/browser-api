package main

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"

)

const version = "0.1.0"

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(1)
	}

	cmd := os.Args[1]
	switch cmd {
	case "serve":
		serveCmd(os.Args[2:])
	case "status":
		statusCmd(os.Args[2:])
	case "pair":
		pairCmd(os.Args[2:])
	case "version", "--version", "-v":
		fmt.Println("browser-api", version)
	case "help", "--help", "-h":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n", cmd)
		printUsage()
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`browser-api — use your real Chrome browser as an API

Commands:
  serve [--port PORT]   Run the relay (HTTP + WebSocket) in the foreground
  status                Show relay and extension connection status
  pair                  Print a pairing code for the Chrome extension
  version               Print version
  help                  Show this help

Environment:
  BROWSER_API_PORT      Override the default port (19999)
`)
}

func defaultPort() int {
	if v := os.Getenv("BROWSER_API_PORT"); v != "" {
		// simple parse
		var p int
		fmt.Sscanf(v, "%d", &p)
		if p > 0 {
			return p
		}
	}
	return 19999
}

func configDir() string {
	home, _ := os.UserHomeDir()
	d := filepath.Join(home, ".config", "browser-api")
	os.MkdirAll(d, 0755)
	return d
}

func serveCmd(args []string) {
	fs := flag.NewFlagSet("serve", flag.ExitOnError)
	port := fs.Int("port", defaultPort(), "port to listen on")
	fs.Parse(args)

	srv := NewServer(*port, configDir())
	fmt.Printf("browser-api relay starting on http://127.0.0.1:%d\n", *port)
	fmt.Printf("WebSocket: ws://127.0.0.1:%d/ws\n", *port)
	if err := srv.Run(); err != nil {
		fmt.Fprintf(os.Stderr, "server error: %v\n", err)
		os.Exit(1)
	}
}

func statusCmd(args []string) {
	fs := flag.NewFlagSet("status", flag.ExitOnError)
	port := fs.Int("port", defaultPort(), "port to check")
	fs.Parse(args)

	status, err := CheckStatus(*port)
	if err != nil {
		fmt.Printf("relay: not running (%v)\n", err)
		os.Exit(1)
	}
	fmt.Printf("relay: running on port %d\n", *port)
	fmt.Printf("extension: %s\n", status.Extension)
	fmt.Printf("browser: %s\n", status.Browser)
	fmt.Printf("paired: %v\n", status.Paired)
}

func pairCmd(args []string) {
	fs := flag.NewFlagSet("pair", flag.ExitOnError)
	port := fs.Int("port", defaultPort(), "port of the running relay")
	fs.Parse(args)

	code, err := GeneratePairingCode(*port)
	if err != nil {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
	fmt.Println("Pairing code:", code)
	fmt.Println()
	fmt.Println("Enter this code in the browser-api Chrome extension options page.")
	fmt.Println("The extension will connect automatically once paired.")
}
