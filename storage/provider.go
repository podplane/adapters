// Podplane <https://podplane.dev>
// Copyright The Podplane Authors
// SPDX-License-Identifier: Apache-2.0

package storage

import (
	"fmt"
	"strings"
)

// Provider is an object storage provider's slug, as used in configuration.
// Its adapter package's name is the slug without hyphens.
type Provider string

const (
	// AWSS3 is Amazon S3 and S3-compatible stores such as SeaweedFS, through
	// the awss3 package.
	AWSS3 Provider = "aws-s3"
	// GoogleCloudStorage is Google Cloud Storage, through the
	// googlecloudstorage package.
	GoogleCloudStorage Provider = "google-cloud-storage"
	// Filesystem is a local directory, through the filesystem package.
	Filesystem Provider = "filesystem"
)

// Providers returns every object storage provider.
func Providers() []Provider {
	return []Provider{AWSS3, GoogleCloudStorage, Filesystem}
}

// ParseProvider returns the object storage provider whose slug is s. It
// rejects slugs from other categories, such as secrets providers.
func ParseProvider(s string) (Provider, error) {
	for _, p := range Providers() {
		if string(p) == s {
			return p, nil
		}
	}
	valid := make([]string, 0, len(Providers()))
	for _, p := range Providers() {
		valid = append(valid, string(p))
	}
	return "", fmt.Errorf("unknown object storage provider %q, expected one of: %s", s, strings.Join(valid, ", "))
}
