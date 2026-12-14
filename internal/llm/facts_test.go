// Copyright (c) Ultraviolet
// SPDX-License-Identifier: Apache-2.0

package llm

import (
	"strings"
	"testing"
)

func TestSanitizeUnsupportedCVFacts(t *testing.T) {
	source := `Maya Njeri
Nairobi, Kenya

Professional Summary
Customer support professional with four years of experience.

Experience
Customer Support Specialist — Coastline Software | June 2024–Present
Customer Support Associate — Greenline Payments | January 2022–May 2024

Education
Diploma in Information Technology — Coast Institute of Technology | 2021`

	generated := `\documentclass{article}
\begin{document}
Maya Njeri\\
Nairobi, Kenya\\
Phone Number | email@example.com | Github | LinkedIn
\section*{Professional Experience}
Coastline Software\\
June 2024 -- Present\\
\textit{Nairobi, Kenya}
Greenline Payments\\
January 2022 -- May 2024
\section*{Education}
Coast Institute of Technology\\
2019 -- 2021\\
\textit{Nairobi, Kenya}
\end{document}`

	got, changed := SanitizeUnsupportedCVFacts(source, generated)
	if !changed {
		t.Fatal("SanitizeUnsupportedCVFacts() did not report a change")
	}
	if !strings.Contains(got, "Nairobi, Kenya\\\\") {
		t.Error("candidate header location was removed")
	}
	if strings.Contains(got, "\\textit{Nairobi, Kenya}") || strings.Contains(got, "Phone Number") || strings.Contains(got, "email@example.com") || strings.Contains(got, "Github") || strings.Contains(got, "LinkedIn") {
		t.Errorf("unsupported contact or relocated location remains: %s", got)
	}
	if strings.Contains(got, "2019 -- 2021") || !strings.Contains(got, "2021\\\\") {
		t.Errorf("single graduation year was not kept as a single year: %s", got)
	}
	for _, supportedDate := range []string{"June 2024 -- Present", "January 2022 -- May 2024"} {
		if !strings.Contains(got, supportedDate) {
			t.Errorf("supported employment date %q was changed", supportedDate)
		}
	}
}

func TestSanitizeUnsupportedCVFactsKeepsSupportedContacts(t *testing.T) {
	source := `Maya Njeri
maya@example.com | https://linkedin.com/in/maya

Experience
Support Specialist | 2023`
	generated := `\documentclass{article}
\begin{document}
Maya Njeri\\
maya@example.com | https://linkedin.com/in/maya
\section*{Experience}
Support Specialist
\end{document}`

	got, changed := SanitizeUnsupportedCVFacts(source, generated)
	if changed {
		t.Errorf("supported contact details were modified: %s", got)
	}
}
