// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package filesystem

import (
	"errors"
	"fmt"
	"path/filepath"
	"strconv"
	"strings"
)

// Key escaping. Each key segment, split on "/", becomes a file name with
// bytes other than letters, digits, "-", "_" and non-leading "." escaped as
// %XX, and an empty segment written as "%". Directories add dirSuffix, which
// escaping never produces, so the key "a" and the key "a/b" can coexist.
const (
	dirSuffix = "~"
	// maxNameLength is the longest file name most file systems allow.
	maxNameLength = 255
)

// errInvalidKey means a key can't be stored.
var errInvalidKey = errors.New("invalid key")

// keyPath returns the path, relative to the objects directory, that stores
// key.
func keyPath(key string) (string, error) {
	if key == "" {
		return "", fmt.Errorf("%w: empty", errInvalidKey)
	}
	segments := strings.Split(key, "/")
	for i, seg := range segments {
		name := escape(seg)
		if i < len(segments)-1 {
			name += dirSuffix
		}
		if len(name) > maxNameLength {
			return "", fmt.Errorf("%w: segment %q is longer than %d bytes once escaped", errInvalidKey, seg, maxNameLength)
		}
		segments[i] = name
	}
	return filepath.Join(segments...), nil
}

// dirPath returns the path, relative to the objects directory, of the
// directory holding keys that start with prefix's complete segments.
func dirPath(prefix string) string {
	i := strings.LastIndex(prefix, "/")
	if i < 0 {
		return "."
	}
	segments := strings.Split(prefix[:i], "/")
	for j, seg := range segments {
		segments[j] = escape(seg) + dirSuffix
	}
	return filepath.Join(segments...)
}

// pathKey returns the key stored at path, relative to the objects
// directory, or false if no key maps to it.
func pathKey(path string) (string, bool) {
	names := strings.Split(filepath.ToSlash(path), "/")
	for i, name := range names {
		dir := strings.HasSuffix(name, dirSuffix)
		if dir != (i < len(names)-1) {
			return "", false
		}
		seg, ok := unescape(strings.TrimSuffix(name, dirSuffix))
		if !ok {
			return "", false
		}
		names[i] = seg
	}
	return strings.Join(names, "/"), true
}

// escape returns seg as a file name.
func escape(seg string) string {
	if seg == "" {
		return "%"
	}
	var b strings.Builder
	for i := 0; i < len(seg); i++ {
		c := seg[i]
		if 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '_' || c == '.' && i > 0 {
			b.WriteByte(c)
			continue
		}
		fmt.Fprintf(&b, "%%%02X", c)
	}
	return b.String()
}

// unescape reverses escape, returning false for a name escape can't make.
func unescape(name string) (string, bool) {
	if name == "%" {
		return "", true
	}
	if name == "" || name[0] == '.' {
		return "", false
	}
	var b strings.Builder
	for i := 0; i < len(name); i++ {
		if name[i] != '%' {
			b.WriteByte(name[i])
			continue
		}
		if i+3 > len(name) {
			return "", false
		}
		c, err := strconv.ParseUint(name[i+1:i+3], 16, 8)
		if err != nil {
			return "", false
		}
		b.WriteByte(byte(c))
		i += 2
	}
	return b.String(), escape(b.String()) == name
}
