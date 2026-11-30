package tui

// sideQuestionFraming tells a forked session that the next message is a
// side question. The fork carries the parent's whole transcript, often
// mid-task, so without it the model keeps working on that task.
const sideQuestionFraming = `This is a side question, asked in a forked copy of the session. Answer only the question below. Do not continue, resume or take further actions on the task from the original session: no edits and no commands for that task. You may read or inspect things to answer. The original session continues on its own.

Question: `

// frameSideQuestion is the prompt text sent to the fork for a /btw question.
// Both the spawned pane and the in-window path send it through askAside.
func frameSideQuestion(question string) string {
	return sideQuestionFraming + question
}

// askAside sends question to the current session, which must be a fork,
// framed as a side question. The transcript shows the question alone.
func (u *UI) askAside(question string) {
	u.addBlock(&block{kind: kindUser, text: question})
	u.startTurn(frameSideQuestion(question))
}
