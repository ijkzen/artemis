package shellscan

import (
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

// arityByCommand maps a command (or a command and its subcommand) to the number
// of leading words a saved "always" pattern should keep. A single tool word
// such as rm keeps only the executable, so "always" saves "rm *"; a
// multi-command tool such as git keeps its subcommand, so it saves
// "git push *".
var arityByCommand = map[string]int{
	"cat": 1, "chmod": 1, "chown": 1, "cp": 1, "echo": 1, "grep": 1,
	"head": 1, "ln": 1, "ls": 1, "mkdir": 1, "mv": 1, "pwd": 1, "rm": 1,
	"rmdir": 1, "sleep": 1, "tail": 1, "touch": 1, "wc": 1,

	"git": 2, "go": 2, "npm": 2, "npx": 2, "pnpm": 2, "yarn": 2, "bun": 2,
	"cargo": 2, "rustup": 2, "docker": 2, "podman": 2, "kubectl": 2,
	"helm": 2, "terraform": 2, "pulumi": 2, "brew": 2, "pip": 2, "pipenv": 2,
	"poetry": 2, "python": 2, "pyenv": 2, "make": 2, "cmake": 2, "gradle": 2,
	"mvn": 2, "deno": 2, "composer": 2, "bazel": 2, "bundle": 2, "rake": 2,
	"rbenv": 2, "nvm": 2, "volta": 2, "tmux": 2, "systemctl": 2, "kind": 2,
	"minikube": 2, "kustomize": 2, "skaffold": 2, "turbo": 2, "nx": 2,
	"vercel": 2, "heroku": 2, "hugo": 2, "firebase": 2, "flyctl": 2,
	"consul": 2, "vault": 2, "crictl": 2, "mc": 2, "psql": 2, "mysql": 2,
	"mongosh": 2, "redis-cli": 2, "openssl": 2, "ip": 2, "ufw": 2, "wp": 2,

	"aws": 3, "az": 3, "gcloud": 3, "gh": 3, "doctl": 3, "eksctl": 3,
	"cf": 3, "cdk": 3, "sls": 3, "sst": 3, "sfdx": 3,

	"git config": 3, "git remote": 3, "git stash": 3,
	"npm run": 3, "npm exec": 3, "npm init": 3, "npm view": 3,
	"pnpm run": 3, "pnpm exec": 3, "pnpm dlx": 3,
	"yarn run": 3, "yarn dlx": 3,
	"bun run": 3, "bun x": 3, "cargo add": 3, "cargo run": 3,
	"deno task": 3, "docker compose": 3, "docker container": 3,
	"docker image": 3, "docker network": 3, "docker volume": 3,
	"docker builder": 3, "kubectl kustomize": 3, "kubectl rollout": 3,
	"terraform workspace": 3, "pulumi stack": 3, "consul kv": 3,
	"vault auth": 3, "vault kv": 3, "openssl req": 3, "openssl x509": 3,
	"ip addr": 3, "ip link": 3, "ip netns": 3, "ip route": 3,
	"kind create": 3, "mc admin": 3,
}

// patternArity returns the number of leading words to keep for program.
func patternArity(program string, argv []*syntax.Word) int {
	words := []string{program}
	for _, word := range argv {
		lit, ok := literalWord(word)
		if !ok {
			break
		}
		words = append(words, lit)
	}
	for length := len(words); length > 0; length-- {
		if n, ok := arityByCommand[strings.Join(words[:length], " ")]; ok {
			return n
		}
	}
	return 1
}
