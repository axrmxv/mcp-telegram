package app

import (
	"slices"
	"testing"
)

func TestAlbumConfirmationCommand(t *testing.T) {
	for _, ids := range []string{"123", "1,1", "3,2", "0,1", "1,2,3,4,5,6,7,8,9,10,11", "1,03", "a,b"} {
		if _, err := parseCommand([]string{"admin", "confirm-announcement", "album", "--message-ids", ids, "--confirmed"}); err == nil {
			t.Error("allowed invalid ids", ids)
		}
	}
	c, err := parseCommand([]string{"admin", "confirm-announcement", "album", "--message-ids", "1,4,5", "--confirmed"})
	if err != nil || c.outcome.MessageID != 1 || !slices.Equal(c.outcome.MessageIDs, []int64{1, 4, 5}) {
		t.Fatal(c, err)
	}
}
