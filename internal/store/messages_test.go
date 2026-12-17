package store

import "testing"

func TestMessageReasoningStoredAndForked(t *testing.T) {
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	user, err := s.CreateUser("u", nil, false, nil)
	if err != nil {
		t.Fatal(err)
	}
	model := "m"
	conv, err := s.CreateConversation(user.ID, nil, &model, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateMessage(conv.ID, "user", "hi", nil, nil, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	name := "m"
	reply, err := s.CreateMessageWithReasoning(conv.ID, "assistant", "hello", nil, &name, nil, nil, "", "thought about it")
	if err != nil {
		t.Fatal(err)
	}

	check := func(convID int64) {
		t.Helper()
		msgs, err := s.ListMessages(convID)
		if err != nil {
			t.Fatal(err)
		}
		if len(msgs) != 2 || msgs[0].Reasoning != "" || msgs[1].Reasoning != "thought about it" {
			t.Fatalf("messages = %+v", msgs)
		}
	}
	check(conv.ID)

	fork, err := s.ForkConversation(conv.ID, user.ID, reply.ID)
	if err != nil {
		t.Fatal(err)
	}
	check(fork.ID)
}
