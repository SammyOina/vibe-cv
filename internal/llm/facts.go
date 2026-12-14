// Copyright (c) Ultraviolet
// SPDX-License-Identifier: Apache-2.0

package llm

import (
	"regexp"
	"strings"
)

var (
	cvSectionPattern      = regexp.MustCompile(`(?i)\\section\*?\s*\{|(?m)^\s*(?:professional summary|professional experience|work experience|experience|education|skills|projects|certifications|qualifications)\s*$`)
	headerLocationPattern = regexp.MustCompile(`(?m)^\s*([[:upper:]][[:alpha:].'-]*(?:\s+[[:upper:]][[:alpha:].'-]*)?,\s*[[:upper:]][[:alpha:].'-]*(?:\s+[[:upper:]][[:alpha:].'-]*)?)\s*$`)
	yearRangePattern      = regexp.MustCompile(`(?i)\b(?:(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:tember)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\s+)?((?:19|20)\d{2})\s*[-–—]+\s*(?:(?:jan(?:uary)?|feb(?:ruary)?|mar(?:ch)?|apr(?:il)?|may|jun(?:e)?|jul(?:y)?|aug(?:ust)?|sep(?:tember)?|oct(?:ober)?|nov(?:ember)?|dec(?:ember)?)\s+)?((?:19|20)\d{2})\b`)
	yearPattern           = regexp.MustCompile(`\b((?:19|20)\d{2})\b`)
	emailPattern          = regexp.MustCompile(`(?i)\b[A-Z0-9._%+-]+@[A-Z0-9.-]+\.[A-Z]{2,}\b`)
	phonePattern          = regexp.MustCompile(`\+?\d[\d ()-]{6,}\d`)
	contactLabelRE        = regexp.MustCompile(`(?i)phone\s+number|email@example\.com|(?:github|linkedin)`)
	separatorRE           = regexp.MustCompile(`\s*[|·•]\s*`)
	emptyTextitRE         = regexp.MustCompile(`\\textit\s*\{\s*\}`)
)

// SanitizeUnsupportedCVFacts removes a small set of high-confidence unsupported
// details from generated CVs. The model remains responsible for tailoring; this
// guard prevents placeholder contact data, header locations moved into job or
// education entries, and invented year ranges from reaching the saved version.
func SanitizeUnsupportedCVFacts(source, generated string) (string, bool) {
	if source == "" || generated == "" {
		return generated, false
	}

	cleaned := generated
	sectionStart := firstCVSectionIndex(cleaned)
	if sectionStart >= 0 {
		header := cleaned[:sectionStart]
		body := cleaned[sectionStart:]
		for _, location := range headerLocations(source) {
			if strings.Contains(strings.ToLower(body), strings.ToLower(location)) {
				body = replaceFold(body, location, "")
			}
		}
		body = emptyTextitRE.ReplaceAllString(body, "")
		cleaned = header + body
		cleaned = stripUnsupportedHeaderContact(cleaned, source)
	}

	cleaned = sanitizeYearRanges(source, cleaned)

	return cleaned, cleaned != generated
}

func firstCVSectionIndex(text string) int {
	loc := cvSectionPattern.FindStringIndex(text)
	if loc == nil {
		return -1
	}

	return loc[0]
}

func headerLocations(source string) []string {
	end := firstCVSectionIndex(source)
	if end < 0 {
		return nil
	}

	matches := headerLocationPattern.FindAllStringSubmatch(source[:end], -1)
	locations := make([]string, 0, len(matches))
	for _, match := range matches {
		if len(match) > 1 {
			locations = append(locations, strings.TrimSpace(match[1]))
		}
	}

	return locations
}

func replaceFold(text, old, replacement string) string {
	pattern := regexp.MustCompile(`(?i)` + regexp.QuoteMeta(old))

	return pattern.ReplaceAllString(text, replacement)
}

func stripUnsupportedHeaderContact(generated, source string) string {
	sectionStart := firstCVSectionIndex(generated)
	if sectionStart < 0 {
		return generated
	}

	header := generated[:sectionStart]
	body := generated[sectionStart:]
	lines := strings.Split(header, "\n")
	sourceEmails := make(map[string]bool)
	for _, email := range emailPattern.FindAllString(source, -1) {
		sourceEmails[strings.ToLower(email)] = true
	}
	sourceContactArea := source
	if sourceEnd := firstCVSectionIndex(source); sourceEnd >= 0 {
		sourceContactArea = source[:sourceEnd]
	}
	sourcePhones := phonePattern.FindAllString(sourceContactArea, -1)
	hasGitHubURL := strings.Contains(strings.ToLower(source), "github.com")
	hasLinkedInURL := strings.Contains(strings.ToLower(source), "linkedin.com")
	changed := false

	for i, line := range lines {
		lower := strings.ToLower(line)
		for _, email := range emailPattern.FindAllString(line, -1) {
			if !sourceEmails[strings.ToLower(email)] {
				line = strings.ReplaceAll(line, email, "")
				changed = true
			}
		}
		if strings.Contains(lower, "email") && len(sourceEmails) == 0 {
			line = regexp.MustCompile(`(?i)email(?:\s+address)?`).ReplaceAllString(line, "")
			changed = true
		}
		if strings.Contains(strings.ToLower(line), "phone") && len(sourcePhones) == 0 {
			line = regexp.MustCompile(`(?i)phone(?:\s+number)?`).ReplaceAllString(line, "")
			changed = true
		}
		for _, phone := range phonePattern.FindAllString(line, -1) {
			if len(sourcePhones) == 0 && countDigits(phone) >= 9 {
				line = strings.ReplaceAll(line, phone, "")
				changed = true
			}
		}
		if !hasGitHubURL && strings.Contains(strings.ToLower(line), "github") {
			line = regexp.MustCompile(`(?i)github(?:\.com/[^\s}]+)?`).ReplaceAllString(line, "")
			changed = true
		}
		if !hasLinkedInURL && strings.Contains(strings.ToLower(line), "linkedin") {
			line = regexp.MustCompile(`(?i)linkedin(?:\.com/[^\s}]+)?`).ReplaceAllString(line, "")
			changed = true
		}
		line = separatorRE.ReplaceAllString(line, " ")
		line = strings.TrimSpace(line)
		if contactLabelRE.MatchString(line) && !strings.Contains(strings.ToLower(line), "\\textbf") {
			// Remove a standalone contact line made entirely of unsupported labels.
			if !emailPattern.MatchString(line) && countDigits(line) < 8 && !hasGitHubURL && !hasLinkedInURL && len(sourcePhones) == 0 && len(sourceEmails) == 0 {
				line = ""
			}
		}
		lines[i] = line
	}
	if !changed {
		return generated
	}

	return strings.Join(lines, "\n") + body
}

func countDigits(text string) int {
	count := 0
	for _, r := range text {
		if r >= '0' && r <= '9' {
			count++
		}
	}

	return count
}

func sanitizeYearRanges(source, generated string) string {
	allowedRanges := make(map[string]bool)
	for _, match := range yearRangePattern.FindAllStringSubmatch(source, -1) {
		if len(match) > 2 {
			allowedRanges[match[1]+"-"+match[2]] = true
		}
	}
	sourceYears := make(map[string]bool)
	for _, match := range yearPattern.FindAllStringSubmatch(source, -1) {
		if len(match) > 1 {
			sourceYears[match[1]] = true
		}
	}

	return yearRangePattern.ReplaceAllStringFunc(generated, func(value string) string {
		match := yearRangePattern.FindStringSubmatch(value)
		if len(match) < 3 {
			return value
		}

		start, end := match[1], match[2]
		if allowedRanges[start+"-"+end] {
			return value
		}
		if start == end && sourceYears[end] {
			return end
		}
		if sourceYears[end] && !sourceYears[start] {
			return end
		}

		return ""
	})
}
