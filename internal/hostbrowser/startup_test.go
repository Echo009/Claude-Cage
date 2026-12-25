package hostbrowser

import (
	"bufio"
	"encoding/json"
	"fmt"
	"os"
	"testing"
	"time"
)

// Serve the browser protocol on the real inherited pipes in a test child.
// Reproduce the first launch observed on Windows: all three setup commands
// succeed and a blank target attaches, but its content process never responds.
func TestMain(m *testing.M) {
	if len(os.Args) < 2 || os.Args[1] != "-no-remote" {
		os.Exit(m.Run())
	}
	input, output := testBrowserPipes()
	send := func(message string) { _, _ = output.WriteString(message + "\x00") }
	_, err := os.Stat("profile/closed")
	reopened := err == nil
	scanner := bufio.NewScanner(input)
	scanner.Split(splitMessage)
	for scanner.Scan() {
		var cmd struct {
			ID     int
			Method string
			Params struct {
				Password     string
				ViewportSize struct{ Width, Height int }
			}
		}
		if json.Unmarshal(scanner.Bytes(), &cmd) != nil {
			os.Exit(2)
		}
		switch cmd.Method {
		case "Browser.enable":
			send(`{"method":"Browser.attachedToTarget","params":{"sessionId":"tab"}}`)
			if reopened {
				send(`{"method":"Page.frameAttached","sessionId":"tab","params":{"frameId":"main"}}`)
				send(`{"method":"Page.ready","sessionId":"tab"}`)
			}
		case "Browser.setBrowserProxy":
			if cmd.Params.Password != sampleProxy().Token {
				os.Exit(3)
			}
		case "Page.setViewportSize":
			v := cmd.Params.ViewportSize
			if v.Width == 880 && v.Height == 680 {
				send(`{"method":"Page.navigationCommitted","sessionId":"tab","params":{"frameId":"main","url":"https://demo.invalid/"}}`)
			}
		case "Browser.close":
			if os.WriteFile("profile/closed", nil, 0600) != nil {
				os.Exit(4)
			}
			return
		}
		fmt.Fprintf(output, "{\"id\":%d}\x00", cmd.ID)
	}
	os.Exit(5)
}

func TestMissingInitialFrameRecoversWithSameProfileAndViewport(t *testing.T) {
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	conn, _, stop := openTestBrowser(t, exe, t.TempDir(), sampleProxy())
	defer stop()
	if err := conn.SetReadDeadline(time.Now().Add(12 * time.Second)); err != nil {
		t.Fatal(err)
	}
	_, wait := browserEvents(t, conn)
	wait("https://demo.invalid/")
}
