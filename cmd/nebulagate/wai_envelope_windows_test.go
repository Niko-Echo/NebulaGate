package main

import "testing"

func TestReviewPayloadEnvelope(t *testing.T) {
	for _, s := range []string{"{}", "```json\n{}\n```", "\n```JSON\r\n{}\r\n``` ", "```\n{}\n```"} {
		if string(reviewPayload(s)) != "{}" {
			t.Fatal(s)
		}
	}
	for _, s := range []string{"extra\n```json\n{}\n```", "```json\n{}\n```\nextra", "```json\n{}{}\n```", "```json\n{\"a\":1,\"a\":2}\n```"} {
		if uniqueJSON(reviewPayload(s)) {
			t.Fatal(s)
		}
	}
}
