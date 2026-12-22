package emit

import (
	"cmp"
	"fmt"

	"github.com/Masterminds/semver/v3"
)

// Range is the versions of an agent from Min up to, but not including, Max.
// Empty ends are open; the zero Range is every version.
type Range struct {
	Min string `json:"min,omitempty"`
	Max string `json:"max,omitempty"`
}

// Exactly is the range of one version.
func Exactly(version string) (Range, error) {
	v, err := semver.StrictNewVersion(version)
	if err != nil {
		return Range{}, fmt.Errorf("version %q: %w", version, err)
	}
	// The next version there is.
	next := v.IncPatch().String() + "-0"
	if pre := v.Prerelease(); pre != "" {
		next = fmt.Sprintf("%d.%d.%d-%s.0", v.Major(), v.Minor(), v.Patch(), pre)
	}
	return Range{Min: version, Max: next}, nil
}

func (r Range) String() string {
	switch {
	case r.Min == "" && r.Max == "":
		return "(all)"
	case r.Max == "":
		return r.Min + " and later"
	case r.Min == "":
		return "before " + r.Max
	}
	return "from " + r.Min + " to before " + r.Max
}

func (r Range) check() error {
	for _, s := range []string{r.Min, r.Max} {
		if s == "" {
			continue
		}
		if _, err := semver.StrictNewVersion(s); err != nil {
			return fmt.Errorf("version %q: %w", s, err)
		}
	}
	if r.Min != "" && r.Max != "" && !less(r.Min, r.Max) {
		return fmt.Errorf("version range %s to %s is empty", r.Min, r.Max)
	}
	return nil
}

// less compares two versions that check accepted.
func less(a, b string) bool {
	return semver.MustParse(a).LessThan(semver.MustParse(b))
}

// compareMin orders ranges by where they start; an open Min comes first.
func compareMin(a, b Range) int {
	switch {
	case a.Min == "" || b.Min == "":
		return cmp.Compare(len(a.Min), len(b.Min))
	default:
		return semver.MustParse(a.Min).Compare(semver.MustParse(b.Min))
	}
}

func (r Range) overlaps(o Range) bool {
	return (r.Max == "" || o.Min == "" || less(o.Min, r.Max)) &&
		(o.Max == "" || r.Min == "" || less(r.Min, o.Max))
}

// intersect is the versions in both; the ranges must overlap.
func (r Range) intersect(o Range) Range {
	if o.Min != "" && (r.Min == "" || less(r.Min, o.Min)) {
		r.Min = o.Min
	}
	if o.Max != "" && (r.Max == "" || less(o.Max, r.Max)) {
		r.Max = o.Max
	}
	return r
}

// startsBefore reports whether r has versions below version.
func (r Range) startsBefore(version string) bool {
	return version != "" && (r.Min == "" || less(r.Min, version))
}

// endsBefore reports whether every version in r is below version.
func (r Range) endsBefore(version string) bool {
	return version != "" && r.Max != "" && !less(version, r.Max)
}

// goesPast reports whether r has versions from version on.
func (r Range) goesPast(version string) bool {
	return version != "" && !r.endsBefore(version)
}
