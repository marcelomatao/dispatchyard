// Package agent is the judgment agent: the one program in the broker that
// asks a model anything. The broker starts it once for each digest, which
// holds blockers that one agent of one customer raised, in a cage that leaves
// it nothing but its standard input and output, and it can only propose
// answers: the broker checks each proposal in code before it signs anything.
//
// The two speak JSON values, one after the other. The broker sends a Digest.
// The agent may send Asks, each for one call to a model, which the broker
// makes for it and answers with a Reply, and ends with its Proposals.
package agent

// Digest is the blockers to judge, and what the customer's people have said
// that bears on them. One agent raised them all, so what one of its questions
// does to a model can change the answers to that agent's questions only.
type Digest struct {
	// Notes are what the people who answer wrote for the agent.
	Notes string `json:"notes"`
	// Rules are the customer's rules in force, for questions of level A:
	// answers people confirmed for other kinds of blocker. Questions of
	// level B come with none.
	Rules     []Rule     `json:"rules"`
	Questions []Question `json:"questions"`
	// Top says that a second, better model may be asked.
	Top bool `json:"top"`
}

// Rule is one rule in force, as the agent is told of it.
type Rule struct {
	Kind   string `json:"kind"`
	Repo   string `json:"repo"`
	Answer string `json:"answer"`
	Reason string `json:"reason,omitempty"`
}

// Question is one blocker, without its id, its agent or its customer. The
// agent that raised it wrote every word of it.
type Question struct {
	// N numbers the questions of a digest from 1.
	N        int        `json:"n"`
	Kind     string     `json:"kind,omitempty"`
	Repo     string     `json:"repo,omitempty"`
	Question string     `json:"question"`
	HoldsUp  string     `json:"holds_up"`
	Options  []string   `json:"options"`
	Evidence []Evidence `json:"evidence,omitempty"`
}

// Evidence is one thing the raising agent says it saw.
type Evidence struct {
	Text   string `json:"text"`
	Source string `json:"source,omitempty"`
	SeenAt string `json:"seen_at"`
}

// Message is what the agent sends: an Ask, or its Proposals, which end it.
type Message struct {
	Ask       *Ask        `json:"ask,omitempty"`
	Proposals *[]Proposal `json:"proposals,omitempty"`
}

// Ask is one call to a model. The broker chooses the account, the model and
// the customer: the agent only says whether it wants the better model.
type Ask struct {
	Top             bool   `json:"top"`
	Instructions    string `json:"instructions"`
	Input           string `json:"input"`
	Schema          string `json:"schema"`
	MaxOutputTokens uint32 `json:"max_output_tokens"`
}

// Reply is what the model wrote, or nothing when it did not finish.
type Reply struct {
	Text string `json:"text"`
}

// Proposal is the answer the agent proposes to one question: its option, by
// its number from 1, and why, in a sentence that people read. A question the
// agent proposes nothing for is left to people.
type Proposal struct {
	N      int    `json:"n"`
	Option int    `json:"option"`
	Reason string `json:"reason"`
}
