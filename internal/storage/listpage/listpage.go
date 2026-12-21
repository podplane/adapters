// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package listpage

import (
	"slices"
	"strings"

	"github.com/podplane/adapters/storage"
)

// defaultLimit is how many results a page holds when ListOptions.Limit is
// zero, matching S3.
const defaultLimit = 1000

// FromKeys returns the page of keys that opts selects, describing each object
// with info. Keys may be in any order and may include keys outside
// opts.Prefix. A page token is the last key or prefix of the page before.
func FromKeys(keys []string, opts storage.ListOptions, info func(key string) storage.ObjectInfo) storage.ListPage {
	limit := opts.Limit
	if limit <= 0 {
		limit = defaultLimit
	}
	keys = slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !strings.HasPrefix(key, opts.Prefix) })
	slices.Sort(keys)

	var page storage.ListPage
	for _, key := range keys {
		if key <= opts.PageToken || (opts.Delimiter != "" && strings.HasSuffix(opts.PageToken, opts.Delimiter) && strings.HasPrefix(key, opts.PageToken)) {
			// Listed on an earlier page, or grouped under the prefix that
			// ended it.
			continue
		}
		next := key
		if i := strings.Index(key[len(opts.Prefix):], opts.Delimiter); opts.Delimiter != "" && i >= 0 {
			next = key[:len(opts.Prefix)+i+len(opts.Delimiter)]
			if len(page.Prefixes) > 0 && page.Prefixes[len(page.Prefixes)-1] == next {
				continue
			}
		}
		if len(page.Objects)+len(page.Prefixes) == limit {
			page.NextPageToken = lastResult(page)
			break
		}
		if next == key {
			page.Objects = append(page.Objects, info(key))
		} else {
			page.Prefixes = append(page.Prefixes, next)
		}
	}
	return page
}

// lastResult returns the lexically last key or prefix on a page.
func lastResult(page storage.ListPage) string {
	var last string
	if n := len(page.Objects); n > 0 {
		last = page.Objects[n-1].Key
	}
	if n := len(page.Prefixes); n > 0 && page.Prefixes[n-1] > last {
		last = page.Prefixes[n-1]
	}
	return last
}
