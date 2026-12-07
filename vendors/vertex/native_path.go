package vertexVendor

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/TykTechnologies/midsommar/v2/models"
)

// ErrNativePathScope is wrapped by every refusal of CheckNativePath. The
// proxy answers it with 403.
var ErrNativePathScope = errors.New("vertex path refused")

// CheckNativePath checks that a native Vertex path (what follows
// /llm/{rest|stream}/{slug}) reaches only the LLM's configured project and
// location. The LLM's Google identity may reach other projects and locations,
// so a path naming any other pair is refused, never rewritten. Both forms of
// the path are checked: the REST route sends the caller's escaping upstream,
// the stream route re-escapes the decoded path. Refused:
//
//   - an encoded slash (%2F) or a dot segment (., .., also percent-encoded);
//   - a projects segment not followed by {project}/locations/{location};
//   - a project or location other than the configured one (compared exactly,
//     so the project's number is refused where its ID is configured);
//   - any projects segment on an LLM whose endpoint names no project and
//     location (a URL endpoint without /projects/{p}/locations/{l}).
//
// A path naming no project (a Gemini API path) is not this check's concern.
func CheckNativePath(llm *models.LLM, escapedPath, decodedPath string) error {
	if strings.Contains(strings.ToLower(escapedPath), "%2f") {
		return fmt.Errorf("%w: the path contains an encoded slash (%%2F)", ErrNativePathScope)
	}
	project, location, ok := ProjectLocation(llm)
	for _, p := range []struct {
		path    string
		escaped bool
	}{{escapedPath, true}, {decodedPath, false}} {
		segs := strings.Split(p.path, "/")
		for i, seg := range segs {
			if p.escaped {
				s, err := url.PathUnescape(seg)
				if err != nil {
					return fmt.Errorf("%w: the path is not validly escaped", ErrNativePathScope)
				}
				segs[i] = s
			}
		}
		if err := checkSegments(segs, project, location, ok); err != nil {
			return err
		}
	}
	return nil
}

// checkSegments applies CheckNativePath's rules to a decoded path's segments.
func checkSegments(segs []string, project, location string, configured bool) error {
	for i, seg := range segs {
		if seg == "." || seg == ".." {
			return fmt.Errorf("%w: the path contains a dot segment", ErrNativePathScope)
		}
		if !strings.EqualFold(seg, "projects") {
			continue
		}
		if !configured {
			return fmt.Errorf("%w: this LLM's endpoint names no project and location, so a path naming a project is refused; "+
				"set the endpoint to project:location or to a URL ending in /v1/projects/{project}/locations/{location}", ErrNativePathScope)
		}
		if i+3 >= len(segs) || !strings.EqualFold(segs[i+2], "locations") {
			return fmt.Errorf("%w: a projects segment must be followed by {project}/locations/{location}", ErrNativePathScope)
		}
		// A method on the location itself (locations/{l}:method) ends the
		// location segment with it.
		loc, _, _ := strings.Cut(segs[i+3], ":")
		if segs[i+1] != project || loc != location {
			return fmt.Errorf("%w: this LLM may only reach project %q in location %q", ErrNativePathScope, project, location)
		}
	}
	return nil
}
