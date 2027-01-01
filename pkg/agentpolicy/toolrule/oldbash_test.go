package toolrule

import (
	"testing"

	"github.com/stretchr/testify/assert"

	"github.com/TykTechnologies/midsommar/v2/pkg/agentpolicy/permission"
)

// The shells of the systems don't all find the end of a substitution in the
// same place. If they may differ, it is a gap.
func TestSubstitution_EndDiffers(t *testing.T) {
	s := rules(t, "deny shell:own-plugin *")
	bodies := []string{
		"a # b \\\n<<E c\nd\nE\n",
		"cat <<'E'\n)\nE\n",
		"cat <<E\n1) a\nE\n",
		"cat <<'EE'\nE\\\nE\na\nEE\n",
		"true # a \\\necho 'b\na # '\n",
		"cat <<E; cat <<F\n{\nE\n)\na\nF\n",
		"cat <<'E'\n$'a\\nE'\nE\n",
		"cat <<'E'\n${a)\nb\nE\n",
		"true # )\n",
		"cat <<'E'\nit's\nE\n) ' ) ; a #'; echo $(b",
	}
	for _, os := range []string{"linux", "darwin", "windows"} {
		for _, body := range bodies {
			for _, around := range [][2]string{{"echo $(", ")"}, {"v=$(", ")"}, {"cat <(", ")"}, {"echo $(echo $(", "))"}, {`echo "$(echo $(`, `))"; echo "b"`}, {"echo ${v:-$(", ")}"}} {
				command := around[0] + body + around[1]
				assertGap(t, s.Evaluate(Call{Kind: permission.Shell, Command: command, Shell: POSIX, OS: os}), os+": "+command)
			}
		}
	}
	for _, body := range bodies[3:4] {
		assertGap(t, s.Evaluate(shell(`echo "$(`+body+`)"`)), body)
	}
}

// These are read in the same way everywhere, or are text.
func TestSubstitution_EndIsTheSame(t *testing.T) {
	s := rules(t, "deny shell:own-plugin *")
	for _, command := range []string{
		"echo $(ls)", `echo "$(ls)" "$(echo ')')"`, "echo $(echo a # b\n)", "echo $(echo '#' a#b $#)", "echo $(cat <<E\na (b) \"c\"\nE\n)",
		`echo "$(echo "$(echo "a")")"`, "diff <(ls a) <(ls b)", `echo "$(echo "${v:-a}" | wc -l)"`,
		"git commit -m \"$(cat <<'EOF'\nfix: a (b)\n\n- c: `d` and \"e\"\n\nCo-Authored-By: A <a@example.com>\nEOF\n)\"",
		"git commit -m \"$(cat <<'EOF'\nfix: don't a (b)\n\n1) c # d\nEOF\n)\" && git status",
		"git commit -m \"$(cat <<EOF\nfix: a\n\nit isn't b, and it doesn't c\nEOF\n)\"",
	} {
		assert.Equal(t, Decision{}, s.Evaluate(shell(command)), command)
	}
}
