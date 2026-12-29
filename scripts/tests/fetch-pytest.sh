#!/usr/bin/env bash
# Installs the pinned pytest and pytest-xdist that the tests of `reconc failures` run, and prints
# the value for RECONC_TEST_PYTEST. Reconc itself needs none: it uses the pytest
# of the project.
# Usage: scripts/tests/fetch-pytest.sh EMPTY_DIRECTORY
set -euo pipefail

[ "$#" -eq 1 ] && [ -d "$1" ] || { printf 'usage: %s EMPTY_DIRECTORY\n' "$0" >&2; exit 2; }
target="$(cd "$1" && pwd -P)"
python3 -m venv "$target/venv"
cat > "$target/requirements.txt" <<'REQUIREMENTS'
execnet==2.1.2 --hash=sha256:67fba928dd5a544b783f6056f449e5e3931a5c378b128bc18501f7ea79e296ec
iniconfig==2.3.1 --hash=sha256:9121e2c1fdb355232495be3194c8dfe87ccc2d5dee45947b78e68f499790d7a7
packaging==26.4 --hash=sha256:81383611a09c1bc0b08b76e0fd5829d7c6824c65b27a6aee339da133f4233ea2
pluggy==1.7.0 --hash=sha256:7dd7b0d8832ba3cb632c306926ded123429211b83641b35dc5c41ad2d34f9bec
pygments==2.21.1 --hash=sha256:25abec17e464ad42ce80606a0f2f9d9097c59868e168ec41f28620c1d74f15e6
pytest==9.2.0 --hash=sha256:07acdcf88ec174f907dc01af70bf52d49b014bbab03faeeade31c96b18c2e588
pytest-xdist==3.9.0 --hash=sha256:e382b84c0dbd00d6183b03ca2e10a1f39778e0fadc9f36a50096417bbb577186
REQUIREMENTS
"$target/venv/bin/python" -m pip install --quiet --disable-pip-version-check --only-binary :all: --require-hashes -r "$target/requirements.txt" >&2
printf '%s\n' "$target/venv/bin/python"
