package toolrule

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

func TestLaunchers(t *testing.T) {
	other := rules(t, "deny shell:other *")
	for _, command := range []string{
		"ssh host ls", "docker exec c ls", "docker compose run app ls", "kubectl exec p -- ls", "su -c ls", "watch ls", "strace ls", "flock f ls",
		"python -c 'x'", "python3.12 -", "python", "echo x | python3", "python <<E\nx\nE", "python $F", "python /dev/stdin", "node -e x", "node --eval=x", "node -r ./a b.js", "deno eval x", "perl -ne x f", "ruby -e x",
		"awk 'BEGIN{system(\"ls\")}'", "awk '{print | \"sh\"}' f", "awk -f p f", "awk $P f",
		"git -c alias.x=!ls x", "git submodule foreach ls", "git rebase --exec=ls main", "git rebase -x ls main", "npx -c ls", "npm exec ls", "uv run ls", "hash -p a b", "compgen -C ls",
		"docker $F", "/usr/bin/ssh host ls", "env ssh host ls", "$(python -c x)",
	} {
		assert.Equal(t, Decision{Gap: NotEvaluable}, other.Evaluate(shell(command)), command)
	}
	for _, command := range []string{
		"python a.py", "python3 -u a.py -c x", "python -m pytest -k run", "python --version", "node a.js", "deno test", "php artisan migrate", "awk '{print $1}' f", "awk -F: '{print $2}' f",
		"docker ps", "docker build -t \"$TAG\" .", "kubectl get pods", "git commit -m run", "git push", "npm run test", "npm test", "npx eslint .", "ssh --version", "uv sync", "hash -r", "echo python -c x", "make test", "go test ./...",
	} {
		assert.Equal(t, Decision{}, other.Evaluate(shell(command)), command)
	}
	// What such a program runs is tried from every word on.
	for _, command := range []string{"ssh host other x", "docker exec c other x", "uv run other x", "git rebase -x 'other x' main"} {
		assert.Equal(t, Deny, other.Evaluate(shell(command)).Outcome, command)
	}
	// An allow rule needs the line as written, whatever it starts.
	assert.Equal(t, Allow, rules(t, "allow shell:docker exec *").Evaluate(shell("docker exec c ls")).Outcome)
}
