package main

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
)

var errInputEnded = errors.New("stopped, and no configuration was written. To set it up without questions, see pgvhost setup -help")

type prompt struct {
	in  *bufio.Reader
	out io.Writer
}

func newPrompt() *prompt {
	return &prompt{in: bufio.NewReader(os.Stdin), out: os.Stdout}
}

func isTerminal(file *os.File) bool {
	info, err := file.Stat()
	return err == nil && info.Mode()&os.ModeCharDevice != 0
}

// ask repeats the question until accept takes the answer. An empty answer means fallback.
func (p *prompt) ask(question, fallback string, accept func(string) error) error {
	hint := ""
	if fallback != "" {
		hint = " [" + fallback + "]"
	}
	for {
		_, _ = fmt.Fprintf(p.out, "%s%s: ", question, hint)
		line, err := p.in.ReadString('\n')
		if err != nil {
			_, _ = fmt.Fprintln(p.out)
			return errInputEnded
		}
		answer := strings.TrimSpace(line)
		if answer == "" {
			answer = fallback
		}
		err = accept(answer)
		if err == nil {
			return nil
		}
		_, _ = fmt.Fprintln(p.out, "  "+strings.ReplaceAll(err.Error(), "\n", "\n  "))
	}
}

// choose returns the index of the choice. The first one is the default.
func (p *prompt) choose(question string, choices ...string) (int, error) {
	_, _ = fmt.Fprintln(p.out, question)
	for i, choice := range choices {
		_, _ = fmt.Fprintf(p.out, "  %d. %s\n", i+1, choice)
	}
	chosen := 0
	err := p.ask("Number", "1", func(answer string) error {
		number, err := strconv.Atoi(answer)
		if err != nil || number < 1 || number > len(choices) {
			return fmt.Errorf("type a number from 1 to %d", len(choices))
		}
		chosen = number - 1
		return nil
	})
	return chosen, err
}
