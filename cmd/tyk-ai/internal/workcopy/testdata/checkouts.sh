#!/bin/bash
# Makes working copies with the real programs in the folder $1, and writes what
# they say about them to $1/want: folder, type, address and revision. The tests
# read them from checkouts.tar.gz, which has what this made with git 2.98, jj 0.48,
# hg 7.2 and svn 1.14 in a container:
#
#   docker run --rm -v "$PWD:/t" <image with the four> bash -c \
#     '/t/checkouts.sh /tmp/c && tar -C /tmp/c --hard-dereference --sort=name --owner=0 --group=0 -czf /t/checkouts.tar.gz .'
set -euo pipefail
mkdir -p "$1/home" "$1/work" && cd "$1"
export HOME=$PWD/home JJ_USER=A JJ_EMAIL=a@example.com
git config --global user.name A
git config --global user.email a@example.com
git config --global init.defaultBranch main
git config --global init.templateDir ''
git config --global protocol.file.allow always
git config --global worktree.useRelativePaths true # the folder is moved
cd work
address=https://alice:s3cret@github.com/acme/shop.git clean=https://github.com/acme/shop
want() { echo "$1|$2|$3|$4" >>../want; }
head() { git -C "$1" rev-parse HEAD; }
commit() { echo "$2" >"$1/a" && git -C "$1" add a && git -C "$1" commit -qm "$2"; }

git init -q git && git -C git remote add origin "$address" && commit git 1 && mkdir -p git/a.d/b
want git git $clean "$(head git)"
want git/a.d/b git $clean "$(head git)"
git -C git worktree add -q ../git-worktree -b other && commit git-worktree 2
want git-worktree git $clean "$(head git-worktree)"

cp -r git/. git-packed && rm -r git-packed/.git/worktrees && git -C git-packed gc -q && git -C git-packed pack-refs --all
want git-packed git $clean "$(head git-packed)"

cp -r git-packed git-detached && commit git-detached 3 && git -C git-detached checkout -q HEAD~1
want git-detached git $clean "$(head git-detached)"

git init -q git-empty && git -C git-empty remote add origin git@github.com:acme/shop.git
want git-empty git $clean ''

git init -q git-local && commit git-local 1
want git-local git '' "$(head git-local)"

git init -q git-super && commit git-super 1
git -C git-super submodule --quiet add ../git-local sub && git -C git-super/sub remote set-url origin "$address"
want git-super/sub git $clean "$(head git-super/sub)"
want git-super git '' "$(head git-super)"

git init -q --object-format=sha256 git-sha256 && commit git-sha256 1
want git-sha256 git '' "$(head git-sha256)"

git init -q --ref-format=reftable git-reftable && git -C git-reftable remote add origin "$address" && commit git-reftable 1
for i in $(seq 300); do echo "create refs/heads/a-branch-with-a-long-name-$i HEAD"; done | git -C git-reftable update-ref --stdin
git -C git-reftable pack-refs --all && commit git-reftable 2 && git -C git-reftable tag -am x v1
git -C git-reftable worktree add -q ../git-reftable-worktree -b other && commit git-reftable-worktree 3
want git-reftable git $clean "$(head git-reftable)"
want git-reftable-worktree git $clean "$(head git-reftable-worktree)"
git init -q --ref-format=reftable git-reftable-empty
want git-reftable-empty git '' ''

change() { jj --ignore-working-copy -R "$1" log --no-graph -r @ -T change_id; }
jj --quiet git init --no-colocate jj && jj --quiet -R jj git remote add origin "$address"
echo 1 >jj/a && (cd jj && jj --quiet commit -m 1) && echo 2 >jj/a && (cd jj && jj --quiet describe -m 2)
want jj jj $clean "$(change jj)"
(cd jj && jj --quiet workspace add ../jj-workspace) && echo 3 >jj-workspace/b && (cd jj-workspace && jj --quiet describe -m 3)
want jj-workspace jj $clean "$(change jj-workspace)"
git clone -q git jj-on-git && git -C jj-on-git remote set-url origin "$address" && jj --quiet git init --colocate jj-on-git
want jj-on-git jj $clean "$(change jj-on-git)"

hg init hg && echo 1 >hg/a && hg -q -R hg add hg/a && hg -R hg commit -u A -m 1 && printf '[ui]\ndefault = x\n[paths]\ndefault = %s#branch\n' "$address" >hg/.hg/hgrc
want hg hg $clean "$(hg -R hg id -i --debug)"
hg -q --config extensions.share= share hg hg-share && sed -i 's/^.*$/..\/..\/hg\/.hg/' hg-share/.hg/sharedpath
want hg-share hg $clean "$(hg -R hg id -i --debug)"
hg init hg-empty
want hg-empty hg '' ''
v2=(--config storage.dirstate-v2.slow-path=allow --config format.use-dirstate-v2=yes)
hg "${v2[@]}" init hg-v2 && echo 1 >hg-v2/a && hg "${v2[@]}" -q -R hg-v2 add hg-v2/a && hg "${v2[@]}" -R hg-v2 commit -u A -m 1
want hg-v2 hg '' "$(hg "${v2[@]}" -R hg-v2 id -i --debug)"

svnadmin create ../shop && sed -i 's/^# anon-access = read/anon-access = write/' ../shop/conf/svnserve.conf
svnserve -d -r "$1" --listen-host 127.0.0.1 --pid-file ../svnserve.pid
trap 'kill "$(cat "$1/svnserve.pid")"; rm -rf "$1/svnserve.pid" "$1/shop" "$1/home"' EXIT
svn -q mkdir -m 1 svn://127.0.0.1/shop/trunk && svn -q co svn://127.0.0.1/shop/trunk svn && mkdir svn/b
want svn svn svn://127.0.0.1/shop 1
want svn/b svn svn://127.0.0.1/shop 1
cp -r svn 'svn@2'
want svn@2 svn svn://127.0.0.1/shop 1

mkdir none
want none unknown '' ''
