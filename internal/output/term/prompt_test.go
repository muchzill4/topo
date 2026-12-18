//go:build linux || darwin

package term_test

import (
	"errors"
	"io"
	"os"
	"slices"
	"syscall"
	"testing"
	"time"

	"github.com/arm/topo/internal/output/term"
	"github.com/chzyer/readline"
	"github.com/creack/pty"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestReadPrompt(t *testing.T) {
	requireValue := func(input string) error {
		if input == "" {
			return errors.New("value is required")
		}
		return nil
	}

	t.Run("edits a prefilled value", func(t *testing.T) {
		terminal := newTestPTY(t, "!\r")
		prompt := term.Prompt{Initial: "hello"}

		got, err := term.ReadPrompt(terminal, terminal, prompt)

		require.NoError(t, err)
		assert.Equal(t, "hello!", got)
	})

	t.Run("accepts a prefilled required value without editing", func(t *testing.T) {
		terminal := newTestPTY(t, "\r\x03")
		prompt := term.Prompt{Initial: "hello", Validate: requireValue}

		got, err := term.ReadPrompt(terminal, terminal, prompt)

		require.NoError(t, err)
		assert.Equal(t, "hello", got)
	})

	t.Run("rejects invalid input before accepting a valid value", func(t *testing.T) {
		terminal := newTestPTY(t, "\rhello\r")
		var validated []string
		prompt := term.Prompt{Content: []string{"Value:"}, Validate: func(input string) error {
			validated = append(validated, input)
			return requireValue(input)
		}}

		got, err := term.ReadPrompt(terminal, terminal, prompt)

		require.NoError(t, err)
		assert.Equal(t, "hello", got)
		assert.Equal(t, []string{"", "hello"}, validated)
	})

	t.Run("shows errors only after invalid Enter and clears them on cursor movement", func(t *testing.T) {
		terminal := newTestPTY(t, "\r\x1b[Dhello\r")
		var errorsShown []string
		prompt := term.Prompt{
			Validate: requireValue,
			Hint: func(input, errorMsg string) string {
				if input == "" {
					errorsShown = append(errorsShown, errorMsg)
				}
				return "   Hint"
			},
		}

		got, err := term.ReadPrompt(terminal, terminal, prompt)

		require.NoError(t, err)
		assert.Equal(t, "hello", got)
		assert.Equal(t, []string{"", "value is required", ""}, slices.Compact(errorsShown))
	})

	for _, shortcut := range []struct {
		name string
		key  string
	}{
		{name: "Ctrl+R", key: "\x12"},
		{name: "Ctrl+O", key: "\x0f"},
	} {
		t.Run("ignores "+shortcut.name+" while editing", func(t *testing.T) {
			terminal := newTestPTY(t, "!"+shortcut.key+"edited\r")
			prompt := term.Prompt{Initial: "hello"}

			got, err := term.ReadPrompt(terminal, terminal, prompt)

			require.NoError(t, err)
			assert.Equal(t, "hello!edited", got)
		})
	}

	t.Run("returns an interrupt on cancellation", func(t *testing.T) {
		terminal := newTestPTY(t, "\x03")
		prompt := term.Prompt{Content: []string{"Value:"}}

		_, err := term.ReadPrompt(terminal, terminal, prompt)

		assert.ErrorIs(t, err, readline.ErrInterrupt)
	})
}

func drainPTYOutput(output io.Reader) error {
	_, err := io.Copy(io.Discard, output)
	if errors.Is(err, syscall.EIO) || errors.Is(err, os.ErrClosed) {
		return nil
	}
	return err
}

func newTestPTY(t *testing.T, keys string) *os.File {
	t.Helper()
	master, terminal, err := pty.Open()
	require.NoError(t, err)
	var readerDone chan error
	t.Cleanup(func() {
		for _, file := range []*os.File{terminal, master} {
			if err := file.Close(); !errors.Is(err, os.ErrClosed) {
				assert.NoError(t, err)
			}
		}
		if readerDone != nil {
			assert.NoError(t, <-readerDone)
		}
	})

	// Queue keys without canonical buffering or Ctrl+C generating a signal.
	_, err = readline.MakeRaw(int(terminal.Fd()))
	require.NoError(t, err)
	require.NoError(t, pty.Setsize(terminal, &pty.Winsize{Rows: 24, Cols: 80}))
	readerDone = make(chan error, 1)
	go func() { readerDone <- drainPTYOutput(master) }()
	sendKeys := func(keys string) error {
		_, err := io.WriteString(master, keys)
		return err
	}
	require.NoError(t, sendKeys(keys))

	watchdogDone := make(chan struct{})
	watchdog := time.AfterFunc(5*time.Second, func() {
		defer close(watchdogDone)
		t.Error("timed out waiting for prompt")
		// A terminal close alone may not interrupt a pending read on macOS.
		assert.NoError(t, sendKeys("\x03"))
	})
	t.Cleanup(func() {
		if !watchdog.Stop() {
			<-watchdogDone
		}
	})
	return terminal
}
