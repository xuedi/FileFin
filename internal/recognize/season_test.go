package recognize

import (
	"path/filepath"
	"testing"
)

// TestSeasonTags covers how a later season names itself in anime releases: a season marker
// beside a dash-style episode number, and a season tag at the end of the title. Each must give
// the season, cut the tag from the title, and count as a stated season.
func TestSeasonTags(t *testing.T) {
	cases := []struct {
		path    string
		title   string
		season  int
		episode int
		stated  bool
	}{
		{"[SubsPlease] Kusuriya no Hitorigoto S2 - 01 (1080p) [A1B2C3D4].mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		{"[Erai-raws] Kusuriya no Hitorigoto S2 - 13v2 [1080p].mkv", "Kusuriya no Hitorigoto", 2, 13, true},
		{"Kusuriya no Hitorigoto S2 01.mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		{"Kusuriya no Hitorigoto Season 2 - 01.mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		{"Kusuriya no Hitorigoto Season 2 - 01 [1080p].mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		{"[SubsPlease] Kusuriya no Hitorigoto 2nd Season - 01 (1080p) [F00DCAFE].mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		{"Kusuriya no Hitorigoto 2nd Season - 05.mkv", "Kusuriya no Hitorigoto", 2, 5, true},
		{"[Group] Mushoku Tensei Second Season - 05 [1080p].mkv", "Mushoku Tensei", 2, 5, true},
		{"Shingeki no Kyojin 3rd Season - 12 [720p].mkv", "Shingeki no Kyojin", 3, 12, true},
		// The season named by the folder alone, files counting episodes only.
		{"Kusuriya no Hitorigoto 2nd Season/[SubsPlease] Kusuriya no Hitorigoto - 01 (1080p) [AAAA0000].mkv", "Kusuriya no Hitorigoto", 1, 1, false},
		{"Show/Season 2/Show - 05.mkv", "Show", 2, 5, true},
		// Continuous numbering and plain episodes state no season.
		{"[SubsPlease] Kusuriya no Hitorigoto - 25v2 (1080p) [DF54DFCB].mkv", "Kusuriya no Hitorigoto", 1, 25, false},
		{"[HorribleSubs] Show - 07 [720p].mkv", "Show", 1, 7, false},
		// Explicit schemes are stated, as before.
		{"Firefly - S01E03.mkv", "Firefly", 1, 3, true},
		{"Firefly 2x05.mkv", "Firefly", 2, 5, true},
		// Roman numerals are left in the title.
		{"[Group] Overlord II - 01 [1080p].mkv", "Overlord II", 1, 1, false},
		// The names the importer writes into the library still read back the same.
		{"(2023) Kusuriya no Hitorigoto - 2x1.mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		{"Kusuriya no Hitorigoto (2023) S02E01.mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		{"Kusuriya no Hitorigoto (2023) - s02e01.mkv", "Kusuriya no Hitorigoto", 2, 1, true},
		// A resolution after a season tag is not an episode.
		{"Deaths.Game.S01.1080p.WEB-DL.mkv", "Deaths Game", 1, 0, true},
		{"Show S01 720p.mkv", "Show", 1, 0, true},
	}
	for _, c := range cases {
		p := FromPath(filepath.FromSlash(c.path))
		if p.Title != c.title || p.Season != c.season || p.Episode != c.episode || p.SeasonStated != c.stated || !p.IsShow {
			t.Errorf("FromPath(%q) = {title:%q s:%d e:%d stated:%t show:%t}, want {title:%q s:%d e:%d stated:%t show:true}",
				c.path, p.Title, p.Season, p.Episode, p.SeasonStated, p.IsShow, c.title, c.season, c.episode, c.stated)
		}
	}
}

func TestSeasonTagFolder(t *testing.T) {
	cases := []struct {
		name   string
		title  string
		season int
	}{
		{"Kusuriya no Hitorigoto 2nd Season (1080p) [Batch]", "Kusuriya no Hitorigoto", 2},
		{"[SubsPlease] Kusuriya no Hitorigoto S2 (1080p) [Batch]", "Kusuriya no Hitorigoto", 2},
		{"Mushoku Tensei Second Season", "Mushoku Tensei", 2},
	}
	for _, c := range cases {
		p := ParseFolder(c.name)
		if p.Title != c.title || p.Season != c.season || !p.SeasonStated {
			t.Errorf("ParseFolder(%q) = {title:%q s:%d stated:%t}, want {title:%q s:%d stated:true}",
				c.name, p.Title, p.Season, p.SeasonStated, c.title, c.season)
		}
	}
	if p := ParseFolder("[SubsPlease] Kusuriya no Hitorigoto (25-48) (1080p) [Batch]"); p.SeasonStated || p.Title != "Kusuriya no Hitorigoto" {
		t.Errorf("a batch range is not a season: %+v", p)
	}
	if !HasExplicitSeason("Kusuriya no Hitorigoto 2nd Season - 01.mkv") {
		t.Error("an ordinal season tag is an explicit season")
	}
}
