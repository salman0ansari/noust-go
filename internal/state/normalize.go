// Copyright (c) 2024-2026 Yago López Prado
// SPDX-License-Identifier: AGPL-3.0-or-later

package state

import (
	"net/url"
	"regexp"
	"strings"
	"time"
)

var (
	labelPattern = regexp.MustCompile(`^[a-z0-9]([a-z0-9-]{0,61}[a-z0-9])?$`)
	tagPattern   = regexp.MustCompile(`^[a-z0-9]([a-z0-9._-]{0,30}[a-z0-9])?$`)
)

// NormalizeDomain accepts only a bare, case-insensitive domain, including
// a single label such as localhost. Do not silently strip ports or paths.
func NormalizeDomain(input string) (string, error) {
	domain := strings.ToLower(strings.TrimSpace(input))
	if domain == "" || len(domain) > 253 {
		return "", ErrInvalidFilter
	}
	for _, label := range strings.Split(domain, ".") {
		if !labelPattern.MatchString(label) {
			return "", ErrInvalidFilter
		}
	}
	return domain, nil
}

func NormalizeTag(input string) (string, error) {
	tag := strings.ToLower(strings.TrimSpace(input))
	if !tagPattern.MatchString(tag) {
		return "", ErrInvalidFilter
	}
	return tag, nil
}

// A repository source may contain credentials in userinfo or query
// arguments. Only publish a recognized HTTP(S) clone location without
// userinfo, query or fragment; omit arbitrary local paths and other forms.
func publicSource(raw *string) *string {
	if raw == nil || strings.ContainsAny(*raw, "\\ \t\r\n") {
		return nil
	}
	u, err := url.Parse(*raw)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return nil
	}
	u.RawQuery, u.Fragment, u.ForceQuery = "", "", false
	userinfo := ""
	if u.User != nil {
		userinfo = "***@"
	}
	source := u.Scheme + "://" + userinfo + u.Host + u.EscapedPath()
	return &source
}

// Match core/timeutil.py: naive timestamps are local to the machine,
// aware timestamps retain their offset and unknown formats pass through.
func isoOffset(value *string) *string {
	if value == nil {
		return nil
	}
	raw := strings.Replace(*value, " ", "T", 1)
	moment, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		moment, err = time.ParseInLocation("2006-01-02T15:04:05", raw, time.Local)
		if err != nil {
			return value
		}
	}
	layout := "2006-01-02T15:04:05"
	if moment.Nanosecond() >= 1000 {
		layout += ".000000"
	}
	result := moment.Format(layout + "-07:00")
	return &result
}
