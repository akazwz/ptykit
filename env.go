package ptykit

import "strings"

// dedupEnv keeps the last value of each key, in order of last appearance. Keys
// are compared without case if foldCase is set. Entries without a key are
// dropped, except the "=C:=C:\dir" form that Windows uses.
func dedupEnv(env []string, foldCase bool) []string {
	seen := make(map[string]bool, len(env))
	out := make([]string, 0, len(env))
	for i := len(env) - 1; i >= 0; i-- {
		kv := env[i]
		j := strings.IndexByte(kv, '=')
		if j == 0 && foldCase {
			if k := strings.IndexByte(kv[1:], '='); k >= 0 {
				j = k + 1
			}
		}
		if j <= 0 {
			continue
		}
		key := kv[:j]
		if foldCase {
			key = strings.ToUpper(key)
		}
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, kv)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}
