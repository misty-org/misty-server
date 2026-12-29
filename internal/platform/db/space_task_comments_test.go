package db

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCanEditTaskCommentForActorEnforcesStrictOwnCommentOwnership(t *testing.T) {
	humanComment := &SpaceTaskComment{
		ID:           "c_human",
		AuthorUserID: "user_owner",
	}
	teammateComment := &SpaceTaskComment{
		ID:           "c_teammate",
		AuthorUserID: "user_other",
	}
	botAComment := &SpaceTaskComment{
		ID:           "c_bot_a",
		AuthorUserID: "user_owner",
		ActorBotID:   "bot_a",
		ActorRunID:   "job_1",
	}
	botBComment := &SpaceTaskComment{
		ID:           "c_bot_b",
		AuthorUserID: "user_owner",
		ActorBotID:   "bot_b",
		ActorRunID:   "job_2",
	}
	chatRun1Comment := &SpaceTaskComment{
		ID:           "c_chat_1",
		AuthorUserID: "user_owner",
		ActorRunID:   "run_chat_1",
	}
	chatRun2Comment := &SpaceTaskComment{
		ID:           "c_chat_2",
		AuthorUserID: "user_owner",
		ActorRunID:   "run_chat_2",
	}

	humanActor := BotActor{}
	botAActor := BotActor{BotID: "bot_a", RunID: "job_99"}
	chatRun1Actor := BotActor{RunID: "run_chat_1"}

	cases := []struct {
		name    string
		comment *SpaceTaskComment
		userID  string
		actor   BotActor
		want    bool
	}{
		{"nil comment refused", nil, "user_owner", humanActor, false},
		{"human edits own comment", humanComment, "user_owner", humanActor, true},
		{"human edits own bot comment", botAComment, "user_owner", humanActor, true},
		{"human edits own chat comment", chatRun1Comment, "user_owner", humanActor, true},
		{"human cannot edit teammate comment", teammateComment, "user_owner", humanActor, false},

		{"bot A edits its own comment", botAComment, "user_owner", botAActor, true},
		{"bot A cannot edit human comment", humanComment, "user_owner", botAActor, false},
		{"bot A cannot edit teammate comment", teammateComment, "user_owner", botAActor, false},
		{"bot A cannot edit bot B comment", botBComment, "user_owner", botAActor, false},
		{"bot A cannot edit ordinary chat comment", chatRun1Comment, "user_owner", botAActor, false},
		{"bot A cannot edit under wrong userID", botAComment, "user_other", botAActor, false},

		{"chat run 1 edits its own comment", chatRun1Comment, "user_owner", chatRun1Actor, true},
		{"chat run 1 cannot edit human comment", humanComment, "user_owner", chatRun1Actor, false},
		{"chat run 1 cannot edit teammate comment", teammateComment, "user_owner", chatRun1Actor, false},
		{"chat run 1 cannot edit bot A comment", botAComment, "user_owner", chatRun1Actor, false},
		{"chat run 1 cannot edit chat run 2 comment", chatRun2Comment, "user_owner", chatRun1Actor, false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := canEditTaskCommentForActor(tc.comment, tc.userID, tc.actor); got != tc.want {
				t.Fatalf("canEditTaskCommentForActor = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestSpaceTaskCommentJSONOmitsActorFields(t *testing.T) {
	raw, err := json.Marshal(SpaceTaskComment{
		ID:           "c_1",
		TaskID:       "t_1",
		AuthorUserID: "user_1",
		Body:         "hello",
		ActorBotID:   "bot_secret",
		ActorRunID:   "run_secret",
	})
	if err != nil {
		t.Fatal(err)
	}
	text := string(raw)
	if strings.Contains(text, "bot_secret") || strings.Contains(text, "run_secret") {
		t.Fatalf("comment JSON leaked actor metadata: %s", text)
	}
}
