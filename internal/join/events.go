// Package join lets a machine join a customer: an admin makes a join code
// that works once and expires in minutes, and the machine's node agent
// trades it, with a request for its own key, for a short-lived
// certificate that names it, which it renews with itself before it
// expires. Codes are kept only as their SHA-256, in the customer's log. A
// node of a Kubernetes cluster an admin listed needs no code: its agent
// joins with the token the cluster signed for its pod, which names the node.
package join

import (
	"crypto/rand"
	"encoding/json"
	"time"

	"github.com/marcelomatao/dispatchyard/internal/eventlog"
)

// The event types, with the JSON data each carries (schema version 1).
const (
	// TypeCodeMade: {"code_hash", "machine", "expires_at"}, a join code
	// for the machine, kept only as the hex SHA-256 of the code.
	TypeCodeMade = "dev.dispatchyard.machine.join_code_made"
	// TypeJoined: {"code_hash", "machine", "serial", "not_after"}, the code
	// traded for the machine's first certificate.
	TypeJoined = "dev.dispatchyard.machine.joined"
	// TypeNodeJoined: {"cluster", "pod_uid", "machine", "serial",
	// "not_after"}, a Kubernetes node's agent joined with its pod's service
	// account token, checked against the listed cluster.
	TypeNodeJoined = "dev.dispatchyard.machine.node_joined"
	// TypeRenewed: {"machine", "serial", "not_after"}, a certificate the
	// machine renewed with its own, still valid, one.
	TypeRenewed = "dev.dispatchyard.machine.certificate_renewed"
)

const (
	schemaVersion = 1
	source        = "/machines"
	brokerActor   = "broker"
)

type codeData struct {
	CodeHash  string    `json:"code_hash"`
	Machine   string    `json:"machine"`
	ExpiresAt time.Time `json:"expires_at"`
}

type certData struct {
	CodeHash string    `json:"code_hash,omitempty"`
	Machine  string    `json:"machine"`
	Serial   string    `json:"serial"`
	NotAfter time.Time `json:"not_after"`
}

type nodeData struct {
	Cluster  string    `json:"cluster"`
	PodUID   string    `json:"pod_uid"`
	Machine  string    `json:"machine"`
	Serial   string    `json:"serial"`
	NotAfter time.Time `json:"not_after"`
}

func newEvent(c eventlog.CustomerID, actor, typ, subject string, at time.Time, data any) eventlog.Event {
	b, err := json.Marshal(data)
	if err != nil {
		panic("join: marshal event data: " + err.Error()) // plain structs always marshal
	}
	return eventlog.Event{
		ID: rand.Text(), Source: source, Type: typ, Subject: subject, Time: at.UTC(),
		DataContentType: "application/json", Data: b, Customer: c, Actor: actor, SchemaVersion: schemaVersion,
	}
}
