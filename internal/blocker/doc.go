// Package blocker takes in the blockers agents raise: it checks every field of
// a raise_blocker input against version 1 of the tool's published schema and
// the broker's own bounds on time, masks the secrets in its free text, seals
// the sensitive fields with the customer's key and returns the event that
// records the blocker. It knows no transport; the MCP handler calls it.
//
// # Masked, sealed and clear fields
//
// Every free-text field is masked with package mask before it is kept,
// sealed or returned, so a secret an agent pasted is never stored, not even
// encrypted. The masked text is then split in two:
//
//   - Sealed, with the customer's key from package sealing: the question, the
//     options, what the blocker holds up, and each piece of evidence's text
//     and source. These are what the agent saw and wrote, and may hold
//     customer data the mask cannot recognise. They are sealed together, bound
//     to the blocker's id, so they open only as that blocker's content, and
//     destroying the customer's key makes them unreadable.
//   - Clear, for indexing, routing, deadlines and the checks before anyone
//     sees a blocker: the blocker's id, the customer, the agent, the session
//     id, the level, the deadline, when it was raised and when each piece of
//     evidence was seen. The ids are made by the broker, set by its admin or held
//     to a fixed alphabet, and the rest are a letter and times, so none can
//     carry what the agent saw.
package blocker
