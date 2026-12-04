package tui

import acp "github.com/gfx-labs/go-acp"

// sideQuestionFraming is the fallback for agents without fork prompt support.
const sideQuestionFraming = `This is a side question, asked in a forked copy of the session. Answer only the question below. Do not continue, resume or take further actions on the task from the original session: no edits and no commands for that task. You may read or inspect things to answer. The original session continues on its own.

Question: `

// supportsForkPrompt reads the towa extension to ACP's fork capability.
// The flag advertises support, not whether a fork prompt is configured.
func supportsForkPrompt(fork *acp.SessionForkCapabilities) bool {
	if fork == nil {
		return false
	}
	towa, _ := fork.Meta["towa"].(map[string]any)
	caps, _ := towa["fork"].(map[string]any)
	prompt, _ := caps["prompt"].(bool)
	return prompt
}

// askAside sends a side question to the fork in either window. The transcript
// shows the question alone, even when wist adds fallback framing.
func (u *UI) askAside(question string) {
	u.addBlock(&block{kind: kindUser, text: question})
	if !u.forkPromptOK {
		question = sideQuestionFraming + question
	}
	u.startTurn(question)
}
