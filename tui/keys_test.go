package main

import (
	"testing"

	tea "charm.land/bubbletea/v2"
)

// Input handling as bubbletea v2 delivers it: printable keys carry Text,
// special keys only a Code, and a bracketed paste is its own message.
func TestPromptInputUnderBubbleteaV2(t *testing.T) {
	press := func(m model, k tea.KeyPressMsg) model {
		t.Helper()
		next, _ := m.Update(k)
		return next.(model)
	}
	m := model{mode: modeSend}
	for _, r := range "ab" {
		m = press(m, tea.KeyPressMsg{Code: r, Text: string(r)})
	}
	m = press(m, tea.KeyPressMsg{Code: tea.KeySpace, Text: " "})
	m = press(m, tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl}) // types nothing
	m = press(m, tea.KeyPressMsg{Code: tea.KeyUp})             // nor does an arrow
	m = press(m, tea.KeyPressMsg{Code: 'x', Text: "x"})
	m = press(m, tea.KeyPressMsg{Code: tea.KeyBackspace})
	if m.input != "ab " {
		t.Fatalf("input = %q, want %q", m.input, "ab ")
	}

	// Terminals send a pasted newline as \r as often as \n; neither may reach
	// the prompt, nor may any other control character.
	next, _ := m.Update(tea.PasteMsg{Content: "dnas1qq\nqq\rzz\tyy\x1b"})
	m = next.(model)
	if m.input != "ab dnas1qq qq zz yy " {
		t.Fatalf("after paste input = %q, want the pasted text on one line", m.input)
	}

	m = press(m, tea.KeyPressMsg{Code: tea.KeyEscape})
	if m.mode != modeNormal || m.input != "" {
		t.Fatalf("escape left mode=%v input=%q", m.mode, m.input)
	}
	// Outside a prompt a paste is ignored, and ctrl+c quits.
	next, _ = m.Update(tea.PasteMsg{Content: "ignored"})
	if next.(model).input != "" {
		t.Fatal("a paste outside a prompt changed the input")
	}
	_, cmd := m.Update(tea.KeyPressMsg{Code: 'c', Mod: tea.ModCtrl})
	if cmd == nil {
		t.Fatal("ctrl+c returned no command")
	}
	if _, ok := cmd().(tea.QuitMsg); !ok {
		t.Fatal("ctrl+c did not quit")
	}
}

// The screen is drawn in the alternate buffer, which v2 sets on the view
// rather than as a program option.
func TestViewUsesAltScreen(t *testing.T) {
	m := model{c: &Client{base: "http://x"}}
	if v := m.View(); !v.AltScreen || v.Content == "" {
		t.Fatalf("view alt=%v content=%q", v.AltScreen, v.Content)
	}
}
