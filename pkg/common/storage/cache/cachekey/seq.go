package cachekey

var (
	MallocSeq        = Prefix + "MALLOC_SEQ:"
	MallocMinSeqLock = Prefix + "MALLOC_MIN_SEQ:"

	SeqUserMaxSeq  = Prefix + "SEQ_USER_MAX:"
	SeqUserMinSeq  = Prefix + "SEQ_USER_MIN:"
	SeqUserReadSeq = Prefix + "SEQ_USER_READ:"
)

func GetMallocSeqKey(conversationID string) string {
	return MallocSeq + conversationID
}

func GetMallocMinSeqKey(conversationID string) string {
	return MallocMinSeqLock + conversationID
}

func GetSeqUserMaxSeqKey(conversationID string, userID string) string {
	return SeqUserMaxSeq + conversationID + ":" + userID
}

func GetSeqUserMinSeqKey(conversationID string, userID string) string {
	return SeqUserMinSeq + conversationID + ":" + userID
}

func GetSeqUserReadSeqKey(conversationID string, userID string) string {
	return SeqUserReadSeq + conversationID + ":" + userID
}
