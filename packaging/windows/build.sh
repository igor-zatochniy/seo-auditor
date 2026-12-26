#!/usr/bin/env bash
# Збирає SEO Auditor для Windows: теку програми, портативний архів, інсталятор і контрольні суми.
# Працює на Linux. Потрібні Go, curl, zip, unzip, makensis (NSIS 3) і windres з mingw-w64:
#   sudo apt-get install nsis binutils-mingw-w64-x86-64 zip unzip
# Номер версії береться з version.txt; інший можна вказати першим аргументом.
set -euo pipefail

# Та сама версія PostgreSQL, що й у Dockerfile.postgres.
postgres_url=https://registry.npmjs.org/@embedded-postgres/windows-x64/-/windows-x64-16.16.0-beta.19.tgz
postgres_sha256=77dd8768251d210428309a57c5619be138fbb9c8b59f8ba2358e9e13394fd94a
# Бібліотеки Microsoft Visual C++, без яких PostgreSQL не запуститься на чистій Windows.
runtime_url=https://files.pythonhosted.org/packages/c2/6e/7ba5696e9d8c1bcb01352f06e441497c308e84f75aba598400646ab31ca7/msvc_runtime-14.51.36231-cp313-cp313-win_amd64.whl
runtime_sha256=f3c3ac4f733a774f6ae209567e533bfde6f72dc1c10977733bfe09ce01e5b624

here=$(cd "$(dirname "$0")" && pwd)
version=${1:-$(cat "$here/version.txt")}
[[ $version =~ ^[0-9]+\.[0-9]+\.[0-9]+$ ]] || { echo "Версія має вигляд 1.0.0, а не $version" >&2; exit 1; }
cd "$here/../.."
output=$PWD/dist
program="$output/SEO Auditor"
rm -rf "$output"
mkdir -p "$program/licenses/go"
work=$(mktemp -d)
trap 'rm -rf "$work" "$here/../../resource_windows_amd64.syso"' EXIT

# download URL SHA256 ФАЙЛ: завантажує лише той самий файл, з яким збірку перевірено.
download() {
  curl -fsSL --retry 3 "$1" -o "$3"
  echo "$2  $3" | sha256sum -c --quiet -
}

echo "SEO Auditor $version"
sed -e "s/@VERSION@/$version/g" -e "s/@VERSION_NUMBERS@/${version//./,},0/g" "$here/app.rc" > "$work/app.rc"
(cd "$here" && x86_64-w64-mingw32-windres --preprocessor=cat --codepage=65001 -O coff -F pe-x86-64 -i "$work/app.rc" -o "$work/app.syso")
cp "$work/app.syso" resource_windows_amd64.syso
GOOS=windows GOARCH=amd64 CGO_ENABLED=0 go build -trimpath -tags timetzdata \
  -ldflags "-s -w -H windowsgui -X main.defaultMode=desktop" -o "$program/SEO Auditor.exe" .
rm resource_windows_amd64.syso

echo "База даних"
download "$postgres_url" "$postgres_sha256" "$work/postgres.tgz"
download "$runtime_url" "$runtime_sha256" "$work/runtime.zip"
mkdir "$work/postgres"
tar -xzf "$work/postgres.tgz" -C "$work/postgres"
unzip -q -j "$work/runtime.zip" '*/data/Scripts/*' -d "$work/runtime"
native=$work/postgres/package/native
pgsql=$program/pgsql
mkdir -p "$pgsql/bin" "$pgsql/lib" "$pgsql/share/extension"
cp "$native"/bin/{initdb,pg_ctl,postgres}.exe "$pgsql/bin/"
cp "$native"/bin/{icudt67,icuin67,icuio67,icutu67,icuuc67,libcrypto-3-x64,libiconv-2,libintl-9,liblz4,libpq,libssl-3-x64,libxml2,libxslt,libzstd,zlib1}.dll "$pgsql/bin/"
cp "$work"/runtime/{msvcp140,vcruntime140,vcruntime140_1}.dll "$pgsql/bin/"
# Без розширень, прикладів і перекладів PostgreSQL: програма ними не користується.
cp "$native"/lib/{dict_snowball,plpgsql,cyrillic_and_mic,euc2004_sjis2004,latin2_and_win1250,latin_and_mic}.dll "$native"/lib/{euc_,utf8_and_}*.dll "$pgsql/lib/"
cp "$native"/share/*.{bki,sql,txt,sample} "$pgsql/share/"
cp -R "$native"/share/{timezone,timezonesets,tsearch_data} "$pgsql/share/"
cp "$native"/share/extension/plpgsql* "$pgsql/share/extension/"

echo "Ліцензії"
cp LICENSE "$program/licenses/SEO Auditor.txt"
cp "$here"/licenses/* "$program/licenses/"
cp web/static/fonts/LICENSE.txt "$program/licenses/IBM Plex.txt"
GOOS=windows GOARCH=amd64 go list -deps -f '{{with .Module}}{{if .Dir}}{{.Path}}|{{.Dir}}{{end}}{{end}}' . | sort -u | while IFS='|' read -r module dir; do
  [[ $module == github.com/igor-zatochniy/* ]] && continue
  license=$(find "$dir" -maxdepth 1 -iname 'license*' -o -maxdepth 1 -iname 'copying*' | head -1)
  [[ -n $license ]] || { echo "Немає ліцензії: $module" >&2; exit 1; }
  cp "$license" "$program/licenses/go/${module//\//_}.txt"
done

echo "Архів та інсталятор"
size=$(du -sk "$program" | cut -f1)
(cd "$here" && makensis -V2 -INPUTCHARSET UTF8 "-DVERSION=$version" "-DSIZE=$size" "-DPROGRAM=$program" "-DOUTPUT=$output/SEO-Auditor-$version-setup.exe" installer.nsi)
mkdir "$program/data"
cp "$here/portable.txt" "$program/data/README.txt"
cd "$output"
zip -q -9 -r "SEO-Auditor-$version-portable.zip" "SEO Auditor"
sha256sum SEO-Auditor-* | tee SHA256SUMS.txt
