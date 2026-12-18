package answer

import "github.com/marcelomatao/dispatchyard/internal/blocker"

// KindMayAnswer reports whether an answerer of kind k may answer a blocker
// of level l at all. These are the level limits of phase 1, fixed here in
// code and nowhere else: level D only a person, level C a person or a
// manager agent within a level an admin delegated to it, and levels A and B
// only a person, until the rules and the judgment model answer them in
// phase 3. No setting, config field or API parameter reaches them: a role
// or a delegation can only narrow who may answer, within these limits.
//
// Sign and Verify apply them, beside role.MayAnswer's check of the
// answerer's own highest level.
func KindMayAnswer(k Kind, l blocker.Level) bool {
	switch l {
	case blocker.LevelA, blocker.LevelB, blocker.LevelD:
		return k == Person
	case blocker.LevelC:
		return k == Person || k == ManagerAgent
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
