package answer

import "github.com/marcelomatao/dispatchyard/internal/blocker"

// KindMayAnswer reports whether an answerer of kind k may answer a blocker
// of level l at all. These are the level limits, fixed here in code and
// nowhere else: a rule answers level A only, the judgment agent up to level
// B, a manager agent level C only, within a level an admin delegated to it,
// and a person every level, D alone among them. No setting, config field or
// API parameter reaches them: a role, a delegation or a rule can only narrow
// who may answer, within these limits.
//
// Sign and Verify apply them, beside role.MayAnswer's check of the
// answerer's own highest level.
func KindMayAnswer(k Kind, l blocker.Level) bool {
	switch l {
	case blocker.LevelA:
		return k == Person || k == Judgment || k == Rule
	case blocker.LevelB:
		return k == Person || k == Judgment
	case blocker.LevelC:
		return k == Person || k == ManagerAgent
	case blocker.LevelD:
		return k == Person
	}
	return false
}

// ceiling returns the highest level an answerer of kind k may answer, or
// 0 for none: the most it may hold as its own highest level.
func ceiling(k Kind) blocker.Level {
	for l := blocker.LevelD; l >= blocker.LevelA; l-- {
		if KindMayAnswer(k, l) {
			return l
		}
	}
	return 0
}
