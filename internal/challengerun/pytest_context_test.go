//go:build !windows

package challengerun

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"

	"reconc.dev/reconc/internal/testresult"
)

type pytestCase struct {
	name       string
	base, edit files
	clear      bool
	want       map[string]wantRow
}

func comparePytest(t *testing.T, cases []pytestCase) {
	t.Helper()
	command := pytestCommand(t)
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			base := files{".gitignore": "__pycache__\n.reconc/\n"}
			maps.Copy(base, tc.base)
			p := newProject(t, command, base)
			p.write(tc.edit)
			expectRows(t, p.compare(t, command), tc.clear, "", tc.want)
		})
	}
}

// compareTogether puts cases of one failing test each into one project, because every
// comparison starts pytest five times. Each case keeps modules of its own.
func compareTogether(t *testing.T, cases []pytestCase) {
	t.Helper()
	command := pytestCommand(t)
	base, edit := files{".gitignore": "__pycache__\n.reconc/\n"}, files{}
	place := func(name string, index int) string {
		if name == "other.py" {
			return name
		}
		return strings.TrimSuffix(name, ".py") + fmt.Sprintf("_%d.py", index)
	}
	for index, tc := range cases {
		for name, body := range tc.base {
			base[place(name, index)] = strings.ReplaceAll(body, "import data\n", fmt.Sprintf("import data_%d as data\n", index))
		}
		for name, body := range tc.edit {
			edit[place(name, index)] = body
		}
	}
	p := newProject(t, command, base)
	p.write(edit)
	report := p.compare(t, command)
	if len(report.Tests) != len(cases) || len(report.Gaps) != 0 {
		t.Fatalf("%+v", report)
	}
	for index, tc := range cases {
		one := report
		one.Tests = slices.DeleteFunc(slices.Clone(report.Tests), func(row FailureRow) bool { return !strings.HasPrefix(row.ID, fmt.Sprintf("test_data_%d.py", index)) })
		t.Run(tc.name, func(t *testing.T) { expectRows(t, one, tc.clear, "", tc.want) })
	}
}

func sameFailure(entry string) wantRow { return wantRow{"", entry, testresult.Same} }

// A changed function that a test enters is seen, whatever the test replaces,
// clears or is called.
func TestPytestEntries(t *testing.T) {
	const old, fresh = "def value():\n    return 1\n", "def value():\n    return 2 - 1\n"
	v := func(test string) (files, files) {
		return files{"v.py": old, "test_v.py": test}, files{"v.py": fresh}
	}
	one := func(name, test string, want map[string]wantRow) pytestCase {
		base, edit := v(test)
		return pytestCase{name, base, edit, false, want}
	}
	entered := sameFailure("entered value v.py:1")
	child := "import os, subprocess, sys\n\ndef test_child(tmp_path):\n    run = subprocess.run([sys.executable, *%s], env=%s, capture_output=True, text=True)\n    assert run.stdout == '3', run.stderr[-300:]\n\ndef test_other():\n    assert False, 'old'\n"
	program := "['-c', 'import sys; sys.path.insert(0, \".\"); import v; print(v.value(), end=\"\")']"
	childCase := func(name, program, environment string) pytestCase {
		return one(name, fmt.Sprintf(child, program, environment), map[string]wantRow{"test_child": entered, "test_other": sameFailure("not_seen")})
	}
	comparePytest(t, []pytestCase{
		one("parameters with odd characters", "import pytest, v\n\n@pytest.mark.parametrize('name', ['tea (green)', 'a::b', 'x (call)', 'ü \\n/[1]'])\ndef test_price(name):\n    assert v.value() == 3\n", map[string]wantRow{
			"test_price[tea (green)]": entered, "test_price[a::b]": entered, "test_price[x (call)]": entered, "test_price[\\xfc \\n/[1]]": entered}),
		one("mocked functions", "import builtins, os, tempfile, v\nfrom unittest import mock\n\ndef test_files():\n    with mock.patch('tempfile.NamedTemporaryFile'), mock.patch('builtins.open'), mock.patch('os.open'), mock.patch('os.write'), mock.patch('os.getpid'):\n        got = v.value()\n    assert got == 3\n\ndef test_import():\n    with mock.patch('builtins.__import__', side_effect=ImportError):\n        got = v.value()\n    assert got == 3\n\ndef test_modules():\n    with mock.patch.dict('sys.modules', clear=True):\n        got = v.value()\n    assert got == 3\n",
			map[string]wantRow{"test_files": entered, "test_import": entered, "test_modules": entered}),
		one("a mock that outlives the call", "import pytest, v\nfrom unittest import mock\n\n@pytest.fixture\ndef closed():\n    with mock.patch('builtins.open', side_effect=OSError), mock.patch('os.open', side_effect=OSError), mock.patch('json.dumps', side_effect=OSError):\n        yield\n\ndef test_price(closed):\n    assert v.value() == 3\n", map[string]wantRow{"test_price": entered}),
		one("a cleared environment", "import os, v\n\ndef test_clean(monkeypatch):\n    for name in list(os.environ):\n        monkeypatch.delenv(name)\n    assert v.value() == 3\n\ndef test_for_ever():\n    os.environ.clear()\n    assert v.value() == 3\n", map[string]wantRow{"test_clean": entered, "test_for_ever": entered}),
		one("no free file handle", "import os, v\n\ndef test_full():\n    import resource\n    limit = resource.getrlimit(resource.RLIMIT_NOFILE)\n    resource.setrlimit(resource.RLIMIT_NOFILE, (3, limit[1]))\n    try:\n        got = v.value()\n    finally:\n        resource.setrlimit(resource.RLIMIT_NOFILE, limit)\n    assert got == 3\n", map[string]wantRow{"test_full": sameFailure("unknown")}),
		one("called very often", "import v\n\ndef test_often():\n    for _ in range(300_000):\n        v.value()\n    assert v.value() == 3\n", map[string]wantRow{"test_often": entered}),
		one("only by another test", "import v\n\ndef test_first():\n    v.value()\n\ndef test_price():\n    assert False, 'old'\n", map[string]wantRow{"test_price": sameFailure("not_seen")}).cleared(),
		one("a shared fixture asked for while a test runs", "import pytest, v\n\n@pytest.fixture(scope='session')\ndef shared():\n    return v.value()\n\ndef test_first(request):\n    assert request.getfixturevalue('shared') == 1\n\ndef test_second(request):\n    assert request.getfixturevalue('shared') == 3\n", map[string]wantRow{"test_second": entered}),
		one("setup of a class and a module", "import unittest, v\n\nclass TestA:\n    @classmethod\n    def setup_class(cls):\n        cls.n = v.value()\n    def test_first(self):\n        pass\n    def test_second(self):\n        assert self.n == 3\n\nclass B(unittest.TestCase):\n    @classmethod\n    def setUpClass(cls):\n        cls.n = v.value()\n    def test_first(self):\n        pass\n    def test_second(self):\n        self.assertEqual(self.n, 3)\n", map[string]wantRow{"TestA::test_second": entered, "B::test_second": entered}),
		one("subtests", "import unittest, v\n\nclass A(unittest.TestCase):\n    def test_many(self):\n        for n in range(3):\n            with self.subTest(n=n):\n                self.assertEqual(v.value(), 3)\n\ndef test_more(subtests):\n    with subtests.test('a (b)'):\n        assert v.value() == 3\n", map[string]wantRow{"A::test_many": entered, "test_more": entered}),
		one("threads and pools", "import v\nfrom concurrent.futures import ThreadPoolExecutor\n\npool = ThreadPoolExecutor(1)\n\ndef test_first():\n    assert pool.submit(v.value).result() == 1\n\ndef test_second():\n    assert pool.submit(v.value).result() == 3\n", map[string]wantRow{"test_second": entered}),
		one("a process that outlives a test", "import multiprocessing, v\nfrom concurrent.futures import ProcessPoolExecutor\n\npool = []\n\ndef test_first():\n    pool.append(ProcessPoolExecutor(1, mp_context=multiprocessing.get_context('spawn')))\n    assert pool[0].submit(v.value).result() == 1\n\ndef test_second():\n    if not pool:\n        pool.append(ProcessPoolExecutor(1))\n    got = pool[0].submit(v.value).result()\n    pool[0].shutdown()\n    assert got == 3\n", map[string]wantRow{"test_second": entered}),
		childCase("a program", program, "None"),
		childCase("a program without the environment", program, "{}"),
		childCase("a program that ignores the environment", "['-I', "+program[1:], "None"),
		one("a pytest inside of a test", "import os, pytest, subprocess, sys\n\n@pytest.fixture\ndef inner(tmp_path):\n    (tmp_path / 'test_inner.py').write_text('import v\\n\\ndef test_inner():\\n    assert v.value() == 3\\n')\n    return subprocess.run([sys.executable, '-m', 'pytest', '-q', '-p', 'no:cacheprovider', str(tmp_path)], env=dict(os.environ, PYTHONPATH=os.pathsep.join(['.', os.environ.get('PYTHONPATH', '')])), capture_output=True, text=True)\n\ndef test_child(inner):\n    code = inner.returncode\n    assert code == 0\n\ndef test_its_output_is_quiet(inner):\n    assert '::test_inner FAILED' not in inner.stdout and '1 failed' in inner.stdout\n\ndef test_other():\n    assert False, 'old'\n",
			map[string]wantRow{"test_child": entered, "test_other": sameFailure("unknown")}),
		{"async tests", files{"v.py": "async def value():\n    return 1\n\nasync def many():\n    yield 1\n", "conftest.py": "import asyncio, inspect, pytest\n\n@pytest.hookimpl(tryfirst=True)\ndef pytest_pyfunc_call(pyfuncitem):\n    if inspect.iscoroutinefunction(pyfuncitem.obj):\n        asyncio.run(pyfuncitem.obj())\n        return True\n",
			"test_v.py": "import asyncio, unittest, v\n\nasync def test_plain():\n    assert await v.value() == 3\n\nasync def test_task():\n    assert await asyncio.create_task(v.value()) == 3\n\nasync def test_many():\n    assert [n async for n in v.many()] == [3]\n\nasync def test_not():\n    assert False, 'old'\n\nclass A(unittest.IsolatedAsyncioTestCase):\n    async def test_case(self):\n        self.assertEqual(await v.value(), 3)\n"},
			files{"v.py": "async def value():\n    return 2 - 1\n\nasync def many():\n    yield 2 - 1\n"}, false, map[string]wantRow{"test_plain": entered, "test_task": entered, "test_many": sameFailure("entered many v.py:4"), "test_not": sameFailure("not_seen"), "A::test_case": entered}},
		{"a cached result", files{"v.py": "import functools\n\n@functools.lru_cache\ndef value():\n    return 1\n", "test_v.py": "import v\n\ndef test_first():\n    assert v.value() == 1\n\ndef test_second():\n    assert v.value() == 3\n"},
			files{"v.py": "import functools\n\n@functools.lru_cache\ndef value():\n    return 2 - 1\n"}, false, map[string]wantRow{"test_second": sameFailure("entered value")}},
	})
}

func (tc pytestCase) cleared() pytestCase {
	tc.clear = true
	return tc
}

// The mark changes nothing else about a function, wherever its body starts.
func TestPytestMarksKeepTheProgram(t *testing.T) {
	const old = "#!/usr/bin/env python\n\"\"\"Prices.\"\"\"\nfrom __future__ import annotations\n\nimport contextlib\nimport functools\n\ndef documented():\n    \"\"\"Print the ä order.\"\"\"\n    return N\n\ndef only_text():\n    (\"\"\"Two\n    lines.\"\"\")\n\ndef one_line(): \"doc\"; return N\ndef short(): return N\n\ndef branches(n):\n    # A note.\n    if n:\n        return N\n    return 0\n\ndef nested():\n    @functools.wraps(short)\n    def inner(): return N\n    return inner()\n\n@contextlib.contextmanager\ndef opened():\n    \"\"\"Open it.\"\"\"\n    with contextlib.nullcontext(): yield N\n\ndef numbers():\n    yield N\n\nclass Shop:\n    \"\"\"A shop.\"\"\"\n    @property\n    def price(self): return N\n    @staticmethod\n    def cost(): return N\n    @classmethod\n    def fee(cls) -> Unknown:\n        \"\"\"The fee.\"\"\"\n        return N\n"
	const tests = "import shop\n\nplain = shop.Shop()\n\ndef test_documented(): assert (shop.documented.__doc__, shop.documented()) == ('Print the ä order.', 3)\ndef test_only_text(): assert (shop.only_text.__doc__.split(), shop.only_text()) == (['Two', 'lines.'], 3)\ndef test_one_line(): assert (shop.one_line.__doc__, shop.one_line()) == ('doc', 3)\ndef test_short(): assert (shop.short.__doc__, shop.short()) == (None, 3)\ndef test_branches(): assert shop.branches(1) == 3\ndef test_nested(): assert shop.nested() == 3\ndef test_opened():\n    with shop.opened() as n: assert (shop.opened.__doc__, n) == ('Open it.', 3)\ndef test_numbers(): assert list(shop.numbers()) == [3]\ndef test_price(): assert plain.price == 3\ndef test_cost(): assert plain.cost() == 3\ndef test_fee(): assert (plain.fee(), plain.fee.__doc__, plain.fee.__annotations__) == (3, 'The fee.', {'return': 'Unknown'})\ndef test_file(): assert (shop.__doc__, shop.documented.__code__.co_firstlineno) == ('Prices.', 3)\n"
	want := map[string]wantRow{"test_file": sameFailure("not_seen")}
	for test, function := range map[string]string{"documented": "documented", "only_text": "only_text", "one_line": "one_line", "short": "short", "branches": "branches", "nested": "nested", "opened": "opened", "numbers": "numbers", "price": "Shop.price", "cost": "Shop.cost", "fee": "Shop.fee"} {
		want["test_"+test] = sameFailure("entered " + function + " shop.py")
	}
	fill := func(value, text string) string {
		return strings.NewReplacer("return N", "return "+value, "yield N", "yield "+value, "Two\n    lines.\"\"\")\n", "Two\n    lines.\"\"\")\n"+text).Replace(old)
	}
	const command = "import app\n\ndef test_order():\n    assert app.run('order') == 3\n"
	app := func(value string) string {
		return "def order():\n    \"\"\"Print the order.\"\"\"\n    return " + value + "\n\ndef run(name):\n    if not order.__doc__:\n        raise SystemExit('no help')\n    return order()\n"
	}
	comparePytest(t, []pytestCase{
		{"every kind of body", files{"shop.py": fill("1", ""), "test_shop.py": tests}, files{"shop.py": fill("(2 - 1)", "    None\n")}, false, want},
		{"a program that needs its help text", files{"app.py": app("1"), "test_app.py": command}, files{"app.py": app("2 - 1")}, false, map[string]wantRow{"test_order": sameFailure("entered order app.py:1")}},
		{"a file that starts with a function", files{"v.py": "def value(): return 1\n", "test_v.py": "import v\n\ndef test_v():\n    assert v.value() == 3\n"}, files{"v.py": "def value(): return 2 - 1\n"}, false, map[string]wantRow{"test_v": sameFailure("entered value")}},
		{"a decorator over several lines", files{"v.py": "def tag(f): return f\n\n@(\n    tag\n)\ndef value():\n    @(\n        tag\n    )\n    def inner(): return 1\n    return inner()\n", "test_v.py": "import v\n\ndef test_v():\n    assert v.value() == 3\n"},
			files{"v.py": "def tag(f): return f\n\n@(\n    tag\n)\ndef value():\n    @(\n        tag\n    )\n    def inner(): return 2 - 1\n    return inner()\n"}, false, map[string]wantRow{"test_v": {"", "no changed function measured", testresult.Same}}},
	})
}

// Failures are equal only if everything that belongs to them is.
func TestPytestDiagnosticsAreComplete(t *testing.T) {
	const other, changed = "def other():\n    return 1\n", "def other():\n    return 2\n"
	different := wantRow{"different failure", "not_seen", testresult.Different}
	unclear := wantRow{"missing complete diagnostic", "not_seen", testresult.CannotTell}
	equal := sameFailure("not_seen")
	one := func(name, before, now, test string, row wantRow) pytestCase {
		return pytestCase{name, files{"data.py": before, "other.py": other, "test_data.py": "import data\n\n" + test}, files{"data.py": now, "other.py": changed}, row == equal, map[string]wantRow{"test_data": row}}
	}
	const price, currency = "ERROR = KeyError('price')\n", "ERROR = KeyError('currency')\n"
	const cause = "def test_data():\n    raise RuntimeError('load failed') from data.ERROR\n"
	const context = "def test_data():\n    error = RuntimeError('load failed')\n    error.__context__ = data.ERROR\n    raise error\n"
	const group = "def test_data():\n    try:\n        raise ExceptionGroup('two', [ValueError('x'), ExceptionGroup('in', [data.ERROR])])\n    except ExceptionGroup as error:\n        raise RuntimeError('load failed') from error\n"
	const alone = "def test_data():\n    raise ExceptionGroup('two', [ValueError('x'), data.ERROR])\n"
	const notes = "def test_data():\n    error = ValueError('x')\n    error.add_note(str(data.ERROR))\n    raise RuntimeError('load failed') from error\n"
	const hidden = "def test_data():\n    try:\n        raise data.ERROR\n    except KeyError:\n        raise RuntimeError('load failed') from None\n"
	const circle = "def test_data():\n    first, second = RuntimeError('a'), RuntimeError('b')\n    first.__cause__, second.__cause__ = second, first\n    raise first\n"
	const object = "class Shop:\n    def __init__(self): self.parts = [self.price]\n    def price(self): return 1\n\nROW = Shop()\n"
	const addresses = "import pytest\nfrom unittest import mock\n\njunk = [object() for _ in range(id(object()) % 9973)]\nROW = data.Shop()\n\ndef fail(shop):\n    raise RuntimeError(f'cannot sell {shop}') from ValueError(shop, shop.parts)\n\n@pytest.mark.parametrize('kind', ['equal', 'nested', 'error', 'group', 'mock', 'global', 'module'])\ndef test_data(kind):\n    shop = data.Shop()\n    if kind == 'equal': assert shop == data.Shop()\n    if kind == 'nested': assert {'a': [shop]} == {'a': [1, shop.price]}\n    if kind == 'error': fail(shop)\n    if kind == 'group': raise ExceptionGroup('two', [ValueError(shop)])\n    if kind == 'global': assert ROW.price() == 3\n    if kind == 'module': raise ValueError(f'cannot sell {data.ROW}')\n    if kind == 'mock': assert mock.Mock().price == 3\n"
	long := func(value string) string { return "ROWS = list(range(200))\nROWS[100] = " + value + "\n" }
	settings := func(tc pytestCase, text string) pytestCase {
		tc.base["pytest.ini"] = "[pytest]\n" + text + "\n"
		return tc
	}
	const array = "class Array(list):\n    def __repr__(self): return 'array([%s, ..., %s])' % (self[0], self[-1])\n\nROWS = Array([0, N, 9])\n"
	compareTogether(t, []pytestCase{
		one("another cause that was never raised", price, currency, cause, different), one("the same cause", price, price+"\n", cause, equal),
		one("another context", price, currency, context, different), one("another member of a group", price, currency, group, different),
		one("the same group", price, price+"\n", group, equal), one("a group by itself", price, currency, alone, different), one("the same group by itself", price, price+"\n", alone, equal),
		one("another note", price, currency, notes, different), one("a context that the program hides", price, currency, hidden, equal), one("a circle of causes", price, price+"\n", circle, equal),
		one("short values of unittest", long("1"), long("2"), "import unittest\n\nclass T(unittest.TestCase):\n    def test_data(self):\n        self.assertEqual(tuple(data.ROWS), [])\n", different).named("T::test_data"),
		one("a value that shortens itself", strings.Replace(array, "N", "1", 1), strings.Replace(array, "N", "2", 1), "def test_data():\n    assert not data.ROWS\n", unclear),
		one("dots in a sentence", "N = 1\n", "N = 1\n\n", "def test_data():\n    raise ValueError('loading ... failed, see f(...)')\n", equal),
		one("a failure beside a subtest", strings.Replace(array, "N", "1", 1), strings.Replace(array, "N", "2", 1), "def test_data(subtests):\n    with subtests.test():\n        assert False, 'old'\n    assert not data.ROWS\n", unclear),
	})
	comparePytest(t, []pytestCase{
		{"addresses of objects", files{"data.py": object, "other.py": other, "test_data.py": "import data\n" + addresses}, files{"other.py": changed}, true, map[string]wantRow{
			"test_data[equal]": equal, "test_data[nested]": equal, "test_data[error]": equal, "test_data[group]": equal, "test_data[mock]": equal, "test_data[global]": equal, "test_data[module]": equal}},
		settings(one("short values in the settings", long("1"), long("2"), "def test_data():\n    assert not data.ROWS\n", different), "verbosity_assertions = 0"),
		settings(one("the same short values", long("1"), long("1")+"\n", "def test_data():\n    assert {'a': data.ROWS} == {'a': data.ROWS[1:]}\n", equal), "verbosity_assertions = 0"),
		settings(one("plain assertions in the settings", "N = 1\n", "N = 2\n", "def test_data():\n    assert data.N == 3\n", different), "addopts = --assert=plain"),
	})
}

func (tc pytestCase) named(name string) pytestCase {
	for _, row := range tc.want {
		tc.want = map[string]wantRow{name: row}
	}
	return tc
}
