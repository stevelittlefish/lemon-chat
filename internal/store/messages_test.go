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
	if err := s.SetConversationReasoningEffort(conv.ID, "low"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateMessage(conv.ID, "user", "hi", nil, nil, nil, nil, ""); err != nil {
		t.Fatal(err)
	}
	name := "m"
	reply, err := s.CreateAssistantMessage(conv.ID, "hello", nil, &name, nil, nil, AssistantMeta{Reasoning: "thought about it", Model: "qwen", ResponseItems: `{"provider_model":"x","items":[]}`, ReasoningEffort: "high"})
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
		if msgs[0].Model != nil || msgs[1].Model == nil || *msgs[1].Model != "qwen" {
			t.Fatalf("model not stored: %v / %v", msgs[0].Model, msgs[1].Model)
		}
		if msgs[0].ResponseItems != "" || msgs[1].ResponseItems != `{"provider_model":"x","items":[]}` {
			t.Fatalf("response items not stored: %q", msgs[1].ResponseItems)
		}
		if msgs[0].ReasoningEffort != "" || msgs[1].ReasoningEffort != "high" {
			t.Fatalf("reasoning effort not stored: %q / %q", msgs[0].ReasoningEffort, msgs[1].ReasoningEffort)
		}
		c, err := s.GetConversation(convID, user.ID)
		if err != nil || c.ReasoningEffort != "low" {
			t.Fatalf("conversation reasoning effort = %q, err=%v; want low", c.ReasoningEffort, err)
		}
	}
	check(conv.ID)

	fork, err := s.ForkConversation(conv.ID, user.ID, reply.ID)
	if err != nil {
		t.Fatal(err)
	}
	check(fork.ID)
}
