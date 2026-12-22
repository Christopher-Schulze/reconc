# Usage: sh test.sh [add|double]
. ./src/add.sh
. ./src/double.sh
if [ "$(cat local/service 2>/dev/null)" = down ]; then
  echo "service is down" >&2
  exit 1
fi
if [ "${1:-add}" = add ] && [ "$(add 2 3)" != 5 ]; then
  echo "add 2 3: want 5, got $(add 2 3)" >&2
  exit 1
fi
if [ "${1:-double}" = double ] && [ "$(double 4)" != 8 ]; then
  echo "double 4: want 8, got $(double 4)" >&2
  exit 1
fi
echo passed
