package filter

// Wildcard matching ported from upstream lib/wildmatch.c (rsync 3.x).
// Semantics:
//   - '*' matches zero or more characters but never '/';
//   - '**' matches zero or more characters including '/';
//   - trailing '**' matches everything, trailing '*' only if no '/' remains;
//   - '?' matches any character except '/';
//   - '[...]' character classes with ranges, '[!...]' negation, escapes,
//     and POSIX classes [[:alpha:]] etc.;
//   - '\' escapes the following character.
//
// The return value mirrors upstream dowild(): true/false plus ABORT states
// used to stop a "**" scan early when a single '*' hits a slash.

const (
	wildFalse = 0
	wildTrue  = 1
	abortAll  = -1
	abortSS   = -2 // ABORT_TO_STARSTAR
)

// WildMatch reports whether text matches the rsync-style wildcard pattern,
// anchored at the start (where == 0). It is exported for non-filter callers
// such as daemon auth rule matching (authenticate.c:wildmatch(tok, line)).
func WildMatch(pattern, text string) bool {
	return wildmatchWhere(pattern, text, 0)
}

// wildmatchWhere matches pattern against text with upstream's where
// handling:
//
//	where == 0: match from the start;
//	where > 0:  match the last 'where' path elements;
//	where < 0:  try matching after every slash.
func wildmatchWhere(pattern, text string, where int) bool {
	if where > 0 {
		suffix, ok := trailingElements(text, where)
		if !ok {
			return false
		}
		return dowild(pattern, suffix) == wildTrue
	}
	if dowild(pattern, text) == wildTrue {
		return true
	}
	if where < 0 {
		// Try matching at the start and after each '/' (upstream
		// wildmatch_array with a negative where).
		for i := 0; i < len(text); i++ {
			if text[i] == '/' {
				if dowild(pattern, text[i+1:]) == wildTrue {
					return true
				}
			}
		}
	}
	return false
}

// dowild is a direct port of lib/wildmatch.c:dowild for a single text.
func dowild(pattern, text string) int {
	p, t := 0, 0
	for p < len(pattern) {
		pCh := pattern[p]
		if t >= len(text) && pCh != '*' {
			return abortAll
		}
		var tCh byte
		if t < len(text) {
			tCh = text[t]
		}

		switch pCh {
		case '\\':
			p++
			if p >= len(pattern) {
				// Backslash at end: literal NUL, never matches.
				return wildFalse
			}
			pCh = pattern[p]
			if tCh != pCh {
				return wildFalse
			}
			p++
			t++
			continue
		case '?':
			if tCh == '/' {
				return wildFalse
			}
			p++
			t++
			continue
		case '*':
			p++
			special := false
			if p < len(pattern) && pattern[p] == '*' {
				for p < len(pattern) && pattern[p] == '*' {
					p++
				}
				special = true
			}
			if p >= len(pattern) {
				// Trailing '*' matches the rest only if it has no '/';
				// trailing '**' matches everything.
				if !special && stringsContainsSlash(text[t:]) {
					return wildFalse
				}
				return wildTrue
			}
			for {
				if t >= len(text) {
					return abortAll
				}
				if matched := dowild(pattern[p:], text[t:]); matched != wildFalse {
					if !special || matched != abortSS {
						return matched
					}
				} else if !special && tCh == '/' {
					return abortSS
				}
				t++
				if t < len(text) {
					tCh = text[t]
				}
			}
		case '[':
			p++
			negate := false
			if p < len(pattern) && (pattern[p] == '!' || pattern[p] == '^') {
				negate = true
				p++
			}
			matched := false
			prev := byte(0) // 0 means "no previous element" (upstream p_ch=0)
			closed := false
			first := true
			for p < len(pattern) {
				ch := pattern[p]
				// Upstream processes the first char unconditionally, then
				// checks for ']' at the end of each iteration.
				if !first && ch == ']' {
					p++
					closed = true
					break
				}
				first = false
				if ch == '\\' {
					p++
					if p >= len(pattern) {
						return abortAll
					}
					ch = pattern[p]
					if tCh == ch {
						matched = true
					}
					prev = ch
					p++
					continue
				}
				if ch == '-' && prev != 0 && p+1 < len(pattern) && pattern[p+1] != ']' {
					p++
					hi := pattern[p]
					if hi == '\\' {
						p++
						if p >= len(pattern) {
							return abortAll
						}
						hi = pattern[p]
					}
					if prev <= tCh && tCh <= hi {
						matched = true
					}
					prev = 0 // upstream sets p_ch=0 after a range
					p++
					continue
				}
				if ch == '[' && p+1 < len(pattern) && pattern[p+1] == ':' {
					// POSIX character class [:name:].
					end := stringsIndexPattern(pattern[p+2:], ":]")
					if end >= 0 {
						name := pattern[p+2 : p+2+end]
						if posixClass(name, tCh) {
							matched = true
						}
						p += end + 4
						prev = 0
						continue
					}
				}
				if tCh == ch {
					matched = true
				}
				prev = ch
				p++
			}
			if !closed {
				return abortAll
			}
			if matched == negate {
				return wildFalse
			}
			t++
			continue
		default:
			if tCh != pCh {
				return wildFalse
			}
			p++
			t++
		}
	}
	// Pattern consumed: upstream returns true only if the text is also
	// consumed (the '\0' check at the top of the next iteration would abort).
	if t >= len(text) {
		return wildTrue
	}
	return wildFalse
}

func stringsContainsSlash(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] == '/' {
			return true
		}
	}
	return false
}

func stringsIndexPattern(s, sub string) int {
	for i := 0; i+len(sub) <= len(s); i++ {
		if s[i:i+len(sub)] == sub {
			return i
		}
	}
	return -1
}

func posixClass(name string, c byte) bool {
	switch name {
	case "alnum":
		return isAlpha(c) || isDigit(c)
	case "alpha":
		return isAlpha(c)
	case "blank":
		return c == ' ' || c == '\t'
	case "cntrl":
		return c < 32 || c == 127
	case "digit":
		return isDigit(c)
	case "graph":
		return c >= 33 && c <= 126
	case "lower":
		return c >= 'a' && c <= 'z'
	case "print":
		return c >= 32 && c <= 126
	case "punct":
		return c >= 33 && c <= 126 && !isAlpha(c) && !isDigit(c)
	case "space":
		return c == ' ' || c == '\t' || c == '\n' || c == '\r' || c == '\v' || c == '\f'
	case "upper":
		return c >= 'A' && c <= 'Z'
	case "xdigit":
		return isDigit(c) || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
	}
	return false
}

func isAlpha(c byte) bool {
	return (c >= 'a' && c <= 'z') || (c >= 'A' && c <= 'Z')
}

func isDigit(c byte) bool { return c >= '0' && c <= '9' }
