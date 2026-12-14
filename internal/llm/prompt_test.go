// Copyright (c) Ultraviolet
// SPDX-License-Identifier: Apache-2.0

package llm

import (
	"strings"
	"testing"
)

func TestBuildPromptSeparatesRoleRequirementsFromCandidateFacts(t *testing.T) {
	prompt := buildPrompt("CV facts", "Role requirements", []string{"Candidate-provided context"})

	for _, required := range []string{
		"Job Description (target requirements only; not evidence about the candidate):",
		"Original CV (candidate evidence):",
		"Additional Context:",
		"Do not copy a job requirement into the candidate's CV unless it is supported by the CV or additional context.",
	} {
		if !strings.Contains(prompt, required) {
			t.Errorf("buildPrompt() missing factuality instruction %q", required)
		}
	}

	for _, required := range []string{
		"Never invent, infer, or embellish candidate facts",
		"Never add placeholder contact text",
		"Do not move a candidate's header location into an employer or education entry",
		"Keep a single graduation year as a single year",
	} {
		if !strings.Contains(systemPrompt, required) {
			t.Errorf("systemPrompt() missing factuality instruction %q", required)
		}
	}
}
