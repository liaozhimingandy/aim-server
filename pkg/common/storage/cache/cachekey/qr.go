package cachekey

var QRFriendTokenKey = "QR_FRIEND_TOKEN:"

func GetQRFriendTokenKey(creatorUserID string) string {
	return QRFriendTokenKey + creatorUserID
}
