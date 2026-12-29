"""Note which test enters a changed function.

Python loads this file at its start, before any code of the project. The real
functions are bound here once, so a test that replaces or clears something does
not hide an entry. Go puts the name of the marks in front of this text.
"""
import builtins
import itertools
import mmap
import os

SIZE = 1 << 16
# The shared page holds a counter, a byte for a note that got lost, and the
# running test.
LOST, TEXT = 8, 16


def shared_page(path):
    """Every process of the run sees the same page.

    A program can outlive the test that started it, and a test can clear the
    environment. Both ask here for the test that runs at the moment.
    """
    try:
        handle = os.open(path, os.O_RDWR)
    except OSError:
        return bytearray(SIZE)
    try:
        try:
            # No open file that a test could count or close.
            return mmap.mmap(handle, SIZE, trackfd=False)
        except TypeError:
            return mmap.mmap(handle, SIZE)
    except OSError:
        return bytearray(SIZE)
    finally:
        os.close(handle)


def prepare(page):
    create, write, close, process = os.open, os.write, os.close, os.getpid
    flags = os.O_CREAT | os.O_EXCL | os.O_WRONLY
    numbers, noted = itertools.count(), set()

    def current(stamp):
        # An odd counter means that the name is just being written.
        if stamp[0] & 1:
            return b""
        text = bytes(page[TEXT:page.find(b"\0", TEXT)])
        return text if page[:8] == stamp else b""

    def entered(label, reused=False):
        """Note one entry. The counter changes with the test and its phase."""
        stamp = bytes(page[:8])
        if (stamp, label) in noted:
            return
        test = current(stamp)
        if reused and test:
            test = test.rpartition(b" (")[0] + b" (shared)"
        try:
            while True:
                try:
                    handle = create(f"{marker}-{process()}-{next(numbers)}", flags, 0o600)
                    break
                except FileExistsError:
                    pass
            try:
                write(handle, label.encode() + b"\n\n\n" + test)
            finally:
                close(handle)
        except OSError:
            page[LOST] = 1
            return
        if len(noted) > 10000:
            noted.clear()
        noted.add((stamp, label))

    def running(test):
        """Name the test that runs from now on, with its phase."""
        try:
            text = test.replace("\0", "(null)").encode()
        except UnicodeEncodeError:
            text = b""
        if len(text) >= SIZE - TEXT:
            text = b""
        count = int.from_bytes(page[:8], "little") | 1
        page[:8] = count.to_bytes(8, "little")
        page[TEXT:TEXT + len(text) + 1] = text + b"\0"
        page[:8] = (count + 1).to_bytes(8, "little")

    return entered, running, lambda: page[LOST] != 0


# The marked functions find the note by this name, without an import.
builtins._reconc_entry, running, lost = prepare(shared_page(os.path.join(os.path.dirname(marker), "running")))  # noqa: F821
