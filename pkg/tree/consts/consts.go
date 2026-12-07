package consts

import "math"

const (
	KeysIndexSep       = "_"
	DefaultValuesPrio  = int32(math.MaxInt32 - 90)
	DefaultsIntentName = "default"
	RunningValuesPrio  = int32(math.MaxInt32 - 100)
	RunningIntentName  = "running"
	RevertRunningPrio  = int32(math.MaxInt32 - 105)
	RevertRunningName  = "revrun"
	ReplaceValuesPrio  = int32(math.MaxInt32 - 110)
	ReplaceIntentName  = "replace"
	// UnattributedOwnerName owns validation findings that neither an intent
	// nor running content can be blamed for. It never owns a leaf variant.
	UnattributedOwnerName = "unattributed"

	// UserSettableMax maximum priority allowed to be set by a user.
	UserSettableMax = math.MaxInt32 - 500
)
