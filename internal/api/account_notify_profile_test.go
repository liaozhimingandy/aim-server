package api

import (
	"context"
	"errors"
	"testing"

	"aim/aim-server/pkg/common/storage/model"
)

type fakeTeamProfileStore struct {
	user *model.User
	err  error
}

func (f *fakeTeamProfileStore) Take(ctx context.Context, userID string) (*model.User, error) {
	if f.err != nil {
		return nil, f.err
	}
	return f.user, nil
}

func TestAimTeamSenderReadsProfileFromStore(t *testing.T) {
	s := &aimTeamSender{
		users:      &fakeTeamProfileStore{user: &model.User{Nickname: "AIM 团队", FaceURL: "https://file.aim.alsoapp.com/object/aim/avatar/team.png"}},
		teamUserID: "u_aim_team",
		teamNick:   "AIM 团队",
	}
	nick, face := s.teamProfile(context.Background())
	if nick != "AIM 团队" || face != "https://file.aim.alsoapp.com/object/aim/avatar/team.png" {
		t.Fatalf("unexpected profile: nick=%q face=%q", nick, face)
	}
}

func TestAimTeamSenderFallsBackWhenProfileMissing(t *testing.T) {
	s := &aimTeamSender{
		users:      &fakeTeamProfileStore{err: errors.New("db down")},
		teamUserID: "u_aim_team",
		teamNick:   "AIM 团队",
		teamFace:   "",
	}
	nick, face := s.teamProfile(context.Background())
	if nick != "AIM 团队" || face != "" {
		t.Fatalf("unexpected fallback profile: nick=%q face=%q", nick, face)
	}
}