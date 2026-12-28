package main

import (
	"path"
	"regexp"
	"strconv"
	"strings"
	"unicode"
)

var seasonEpisodeRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])s([0-9]{1,2})[ ._-]*e([0-9]{1,3})(?:[^0-9]|$)`)
var crossEpisodeRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])([0-9]{1,2})x([0-9]{1,3})(?:[^0-9]|$)`)
var episodeRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:episode|ep|e)[ ._-]*([0-9]{1,3})(?:[^0-9]|$)`)
var chineseEpisodeRE = regexp.MustCompile(`第([零〇一二两三四五六七八九十百0-9]{1,8})集`)
var plainEpisodeRE = regexp.MustCompile(`^([0-9]{1,3})(?:[ ._-]|$)`)
var chineseSeasonRE = regexp.MustCompile(`第([零〇一二两三四五六七八九十0-9]{1,5})季`)
var namedSeasonRE = regexp.MustCompile(`(?i)(?:^|[^a-z0-9])(?:season[ ._-]*|s)([0-9]{1,2})(?:[^a-z0-9]|$)`)
var multiEpisodeRE = regexp.MustCompile(`(?i)(?:e|ep)[0-9]{1,3}\s*[-~至到]\s*(?:e|ep)?[0-9]{1,3}(?:[^0-9]|$)|s[0-9]{1,2}e[0-9]{1,3}e[0-9]{1,3}|第[0-9一二三四五六七八九十]+[-~至到][0-9一二三四五六七八九十]+集`)
var rawEpisodeRE = regexp.MustCompile(`(?i)(?:episode|ep|e)[ ._-]*([0-9]{1,3})`)

func chineseNumber(s string) int {
	if n, e := strconv.Atoi(s); e == nil {
		return n
	}
	digits := map[rune]int{'零': 0, '〇': 0, '一': 1, '二': 2, '两': 2, '三': 3, '四': 4, '五': 5, '六': 6, '七': 7, '八': 8, '九': 9}
	if !strings.ContainsAny(s, "十百") {
		result := 0
		for _, r := range s {
			d, ok := digits[r]
			if !ok {
				return 0
			}
			result = result*10 + d
		}
		return result
	}
	total, number := 0, 0
	for _, r := range s {
		if d, ok := digits[r]; ok {
			number = d
			continue
		}
		if r == '十' || r == '百' {
			if number == 0 {
				number = 1
			}
			unit := 10
			if r == '百' {
				unit = 100
			}
			total += number * unit
			number = 0
		} else {
			return 0
		}
	}
	return total + number
}
func seriesName(s string) string {
	return strings.Map(func(r rune) rune {
		if r >= 'Ａ' && r <= 'Ｚ' || r >= 'ａ' && r <= 'ｚ' || r >= '０' && r <= '９' {
			r -= 0xfee0
		}
		if unicode.IsLetter(r) || unicode.IsDigit(r) {
			return unicode.ToLower(r)
		}
		return -1
	}, s)
}
func seasonFrom(s string) int {
	if m := chineseSeasonRE.FindStringSubmatch(s); m != nil {
		return chineseNumber(m[1])
	}
	if m := namedSeasonRE.FindStringSubmatch(s); m != nil {
		n, _ := strconv.Atoi(m[1])
		return n
	}
	for _, re := range []*regexp.Regexp{seasonEpisodeRE, crossEpisodeRE} {
		if m := re.FindStringSubmatch(s); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n
		}
	}
	return 0
}
func episodeNumber(name string, season, contextSeason int, allowPlain bool) (int, bool) {
	if !isVideo(Entry{Name: name, File: true}) {
		return 0, false
	}
	lower := strings.ToLower(name)
	for _, junk := range []string{"预告", "花絮", "广告", "推广", "片花", "原声", "trailer", "sample", "bonus", "extras", "ost."} {
		if strings.Contains(lower, junk) {
			return 0, false
		}
	}
	stem := strings.TrimSuffix(name, path.Ext(name))
	if multiEpisodeRE.MatchString(stem) {
		return 0, false
	}
	markers := map[string]bool{}
	for _, m := range rawEpisodeRE.FindAllStringSubmatchIndex(stem, -1) {
		if m[1] < len(stem) && stem[m[1]] >= '0' && stem[m[1]] <= '9' {
			continue
		}
		n, _ := strconv.Atoi(stem[m[2]:m[3]])
		markers[strconv.Itoa(n)] = true
	}
	if len(markers) > 1 {
		return 0, false
	}
	if contextSeason != 0 && contextSeason != season {
		return 0, false
	}
	if n := seasonFrom(stem); n != 0 && n != season {
		return 0, false
	}
	seen := map[int]bool{}
	explicit := false
	for _, re := range []*regexp.Regexp{seasonEpisodeRE, crossEpisodeRE} {
		for _, m := range re.FindAllStringSubmatch(stem, -1) {
			s, _ := strconv.Atoi(m[1])
			n, _ := strconv.Atoi(m[2])
			if s != season {
				return 0, false
			}
			seen[n] = true
			explicit = true
		}
	}
	for _, m := range chineseEpisodeRE.FindAllStringSubmatch(stem, -1) {
		seen[chineseNumber(m[1])] = true
	}
	for _, m := range episodeRE.FindAllStringSubmatch(stem, -1) {
		n, _ := strconv.Atoi(m[1])
		seen[n] = true
	}
	if len(seen) > 1 {
		return 0, false
	}
	for n := range seen {
		return n, n > 0 && n <= 999 && (explicit || season == 1 || contextSeason == season || allowPlain)
	}
	if allowPlain {
		if m := plainEpisodeRE.FindStringSubmatch(stem); m != nil {
			n, _ := strconv.Atoi(m[1])
			return n, n > 0 && n <= 999
		}
	}
	return 0, false
}
func episodeQuality(name string, size int64) int64 {
	lower := strings.ToLower(name)
	quality := int64(0)
	if strings.Contains(lower, "2160") || strings.Contains(lower, "4k") {
		quality = 3
	} else if strings.Contains(lower, "1080") {
		quality = 2
	} else if strings.Contains(lower, "720") {
		quality = 1
	}
	if size > 999999999999 {
		size = 999999999999
	}
	return quality*1000000000000 + size
}
