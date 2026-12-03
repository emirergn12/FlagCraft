package service

import (
	"regexp"
	"strings"
)

// RefactorDeadFlagCode removes dead `if` feature-flag guards for a flag that is permanently at 100%.
// It keeps the enabled branch body, unindents it by one level, and strips any trailing `else` branch.
// Returns the refactored source and the number of blocks removed.
func RefactorDeadFlagCode(source, flagKey string) (string, int) {
	if flagKey == "" || !strings.Contains(source, flagKey) {
		return source, 0
	}

	escapedKey := regexp.QuoteMeta(flagKey)
	// Matches JS/TS and Go style flag checks:
	// e.g. `if (isFeatureEnabled("my-flag", ctx)) {`
	//      `if (await client.isFeatureEnabled('my-flag')) {`
	//      `if evaluator.IsEnabled("my-flag", ctx) {`
	pattern := regexp.MustCompile(
		`(?m)^([ \t]*)if\s*(?:\([^;\n]*?(?:isFeatureEnabled|IsFeatureEnabled|isEnabled|IsEnabled|evaluate|Evaluate)\s*\(\s*["'\x60]` +
			escapedKey +
			`["'\x60][^;\n]*?\)\s*\)|[^;\n]*?(?:isFeatureEnabled|IsFeatureEnabled|isEnabled|IsEnabled|evaluate|Evaluate)\s*\(\s*["'\x60]` +
			escapedKey +
			`["'\x60][^;\n]*?\))\s*\{`,
	)

	replacements := 0
	current := source

	for {
		loc := pattern.FindStringSubmatchIndex(current)
		if loc == nil {
			break
		}

		stmtStart := loc[0]
		indent := current[loc[2]:loc[3]]
		openBraceIdx := loc[1] - 1

		closeBraceIdx, ok := findMatchingBrace(current, openBraceIdx)
		if !ok {
			break
		}

		innerBody := current[openBraceIdx+1 : closeBraceIdx]
		unindentedBody := unindentBlock(innerBody, indent)

		// Check if there is an immediate `else { ... }` block after the `if` closing brace
		endIdx := closeBraceIdx + 1
		afterIf := current[endIdx:]
		elsePrefix := regexp.MustCompile(`^[ \t]*else\s*\{`).FindStringIndex(afterIf)
		if elsePrefix != nil {
			elseOpenBrace := endIdx + elsePrefix[1] - 1
			if elseCloseBrace, ok := findMatchingBrace(current, elseOpenBrace); ok {
				endIdx = elseCloseBrace + 1
			}
		}

		// Clean up leading/trailing blank newline inside the replaced block
		trimmedBody := strings.TrimPrefix(unindentedBody, "\r\n")
		trimmedBody = strings.TrimPrefix(trimmedBody, "\n")
		trimmedBody = strings.TrimRight(trimmedBody, " \t\r\n")

		current = current[:stmtStart] + trimmedBody + current[endIdx:]
		replacements++
	}

	return current, replacements
}

func findMatchingBrace(src string, openIdx int) (int, bool) {
	depth := 0
	inSingle := false
	inDouble := false
	inBacktick := false
	escaped := false

	for i := openIdx; i < len(src); i++ {
		ch := src[i]
		if escaped {
			escaped = false
			continue
		}
		if ch == '\\' && (inSingle || inDouble) {
			escaped = true
			continue
		}
		switch ch {
		case '\'':
			if !inDouble && !inBacktick {
				inSingle = !inSingle
			}
		case '"':
			if !inSingle && !inBacktick {
				inDouble = !inDouble
			}
		case '`':
			if !inSingle && !inDouble {
				inBacktick = !inBacktick
			}
		case '{':
			if !inSingle && !inDouble && !inBacktick {
				depth++
			}
		case '}':
			if !inSingle && !inDouble && !inBacktick {
				depth--
				if depth == 0 {
					return i, true
				}
			}
		}
	}
	return -1, false
}

func unindentBlock(block, baseIndent string) string {
	lines := strings.Split(block, "\n")
	// Detect the extra indent level used inside the block
	extraIndent := ""
	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if trimmed == "" {
			continue
		}
		if strings.HasPrefix(line, baseIndent+"\t") {
			extraIndent = "\t"
			break
		}
		if strings.HasPrefix(line, baseIndent+"    ") {
			extraIndent = "    "
			break
		}
		if strings.HasPrefix(line, baseIndent+"  ") {
			extraIndent = "  "
			break
		}
		break
	}

	if extraIndent == "" {
		return block
	}

	for i, line := range lines {
		if strings.HasPrefix(line, baseIndent+extraIndent) {
			lines[i] = baseIndent + strings.TrimPrefix(line, baseIndent+extraIndent)
		}
	}
	return strings.Join(lines, "\n")
}
