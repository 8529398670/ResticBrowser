#!/usr/bin/env bash
# Make small restic repos to develop and test against. Nothing real is read.
#
# Usage: scripts/make_test_repos.sh [folder]     (default: .run/test-repos)
#
# It makes, inside the folder:
#   src/                the files the snapshots were taken of (last state)
#   alpha  beta  empty  the repos; empty has no snapshots
#   test.pass           the password of all three ("test-only")
#   config-snippet.yaml the restic: section that points at them
#
# alpha has five snapshots of one folder: a moved folder, a renamed file,
# deleted files, changed files, duplicates and awkward names, and one more
# snapshot of a different folder. beta shares some of alpha's files, small and
# large.
set -euo pipefail
cd "$( dirname "${BASH_SOURCE[0]}" )/.."

OUT="${1:-.run/test-repos}"
if [ -e "$OUT" ]; then
	if [ ! -f "${OUT}/.made-by-make-test-repos" ]; then
		echo "Refusing to replace ${OUT}: this script did not make it." >&2
		exit 1
	fi
	rm -rf "$OUT"
fi
mkdir -p "$OUT"
OUT="$( cd "$OUT" && pwd -P )"
touch "${OUT}/.made-by-make-test-repos"

PASS="${OUT}/test.pass"
( umask 077 && printf 'test-only\n' > "$PASS" )
SRC="${OUT}/src"
DOCS="${SRC}/documents"

r() { # r <repo> <restic arguments...>
	local repo="$1"
	shift
	restic -q -r "${OUT}/${repo}" --password-file "$PASS" --cache-dir "${OUT}/.cache" "$@"
}
snap() { # snap <repo> <time> <path> [tag]
	r "$1" backup --host testhost --time "$2" --tag "${4:-daily}" "$3"
}

for repo in alpha beta empty; do r "$repo" init; done

mkdir -p "${DOCS}/notes" "${DOCS}/old-layout/thesis/figures" "${DOCS}/photos" "${DOCS}/many" "${SRC}/elsewhere"
printf 'first version\n' > "${DOCS}/notes/todo.txt"
printf 'stays the same\n' > "${DOCS}/notes/constant.txt"
printf 'chapter one\n' > "${DOCS}/old-layout/thesis/chapter1.md"
head -c 3000000 /dev/urandom > "${DOCS}/old-layout/thesis/figures/large.bin"
printf 'gone after the second snapshot\n' > "${DOCS}/notes/deleted.txt"
printf 'same bytes in two places\n' > "${DOCS}/notes/copy-a.txt"
cp "${DOCS}/notes/copy-a.txt" "${DOCS}/photos/copy-b.txt"
seq 1 2000 > "${DOCS}/notes/report.txt"
cp "${DOCS}/notes/report.txt" "${DOCS}/photos/report copy.txt"
printf 'spaces\n' > "${DOCS}/notes/a file with spaces.txt"
printf 'unicode\n' > "${DOCS}/notes/résumé 日本語 🌸.txt"
printf 'dash\n' > "${DOCS}/notes/--password-file"
printf 'quotes\n' > "${DOCS}/notes/it's \"quoted\" & <b>bold.txt"
printf 'star\n' > "${DOCS}/notes/star*[x].txt"
printf 'newline\n' > "${DOCS}/notes/new
line.txt"
: > "${DOCS}/notes/empty.txt"
printf '<script>document.title = "ran"</script>\n' > "${DOCS}/notes/page.html"
printf '<svg xmlns="http://www.w3.org/2000/svg"><script>document.title = "ran"</script></svg>\n' > "${DOCS}/photos/drawing.svg"
ln -s constant.txt "${DOCS}/notes/link-to-constant"
# A 2x2 png, and a one-page pdf.
base64 -d > "${DOCS}/photos/pixel.png" <<'B64'
iVBORw0KGgoAAAANSUhEUgAAAAIAAAACCAIAAAD91JpzAAAAFklEQVR4nGP8z8DAwMDAxMDAwMDAAAANHQEDasKb6QAAAABJRU5ErkJggg==
B64
printf '%%PDF-1.4\n1 0 obj<</Type/Catalog/Pages 2 0 R>>endobj\n2 0 obj<</Type/Pages/Kids[3 0 R]/Count 1>>endobj\n3 0 obj<</Type/Page/Parent 2 0 R/MediaBox[0 0 300 200]/Contents 4 0 R/Resources<</Font<</F1 5 0 R>>>>>>endobj\n4 0 obj<</Length 44>>stream\nBT /F1 24 Tf 40 100 Td (Restic preview) Tj ET\nendstream endobj\n5 0 obj<</Type/Font/Subtype/Type1/BaseFont/Helvetica>>endobj\ntrailer<</Root 1 0 R>>\n' > "${DOCS}/photos/page.pdf"
for i in $( seq 1 2500 ); do printf '%s\n' "$i" > "${DOCS}/many/file-$( printf '%04d' "$i" ).txt"; done

snap alpha "2025-01-01 10:00:00" "$DOCS"

printf 'second version\n' > "${DOCS}/notes/todo.txt"
snap alpha "2025-02-01 10:00:00" "$DOCS"

rm "${DOCS}/notes/deleted.txt"
mv "${DOCS}/old-layout/thesis" "${DOCS}/thesis"
rmdir "${DOCS}/old-layout"
snap alpha "2025-03-01 10:00:00" "$DOCS"

mv "${DOCS}/thesis/chapter1.md" "${DOCS}/thesis/introduction.md"
printf 'third version, longer\n' > "${DOCS}/notes/todo.txt"
snap alpha "2025-04-01 10:00:00" "$DOCS"

printf 'new\n' > "${DOCS}/notes/new.txt"
snap alpha "2025-05-01 10:00:00" "$DOCS" "monthly"

printf 'elsewhere\n' > "${SRC}/elsewhere/other.txt"
snap alpha "2025-05-02 10:00:00" "${SRC}/elsewhere"

printf 'only in beta\n' > "${DOCS}/notes/beta.txt"
snap beta "2025-06-01 10:00:00" "$DOCS"

cat > "${OUT}/config-snippet.yaml" <<YAML
restic:
  repos:
    - name: Alpha
      path: ${OUT}/alpha
      password_file: ${PASS}
    - name: Beta
      path: ${OUT}/beta
      password_file: ${PASS}
    - name: Empty
      path: ${OUT}/empty
      password_file: ${PASS}
YAML
echo "Made ${OUT}"
r alpha snapshots --compact
r beta snapshots --compact
