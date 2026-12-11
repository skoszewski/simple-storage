#!/usr/bin/env python3
# Created by Claude Agent using changelog-release skill.
#
# (C) 2026 Sławomir Koszewski
#
# License: MIT (https://opensource.org/license/mit)
"""Write the entries of CHANGELOG.md and release the newest one: commit it and, with --push, publish it.

Usage:

    ./release.py --add-entry VERSION --summary TEXT --item TEXT [--item TEXT ...]
    ./release.py --modify-entry [--version VERSION] --summary TEXT --item TEXT [--item TEXT ...]
    ./release.py [-n] [--no-tag] [--push]

A release of version x.y.z is tagged vx.y.z; an x.y.z-n release is pushed without a tag. Run
./release.py --help for the options.
"""

import argparse
import datetime
import pathlib
import re
import shlex
import subprocess
import sys

#: The name the script is run as.
PROGRAM = pathlib.Path(sys.argv[0]).name

#: The top directory of the Git repository of the current directory; set by main.
ROOT = None

#: The name of the changelog in the repository.
CHANGELOG = 'CHANGELOG.md'

#: The format of the date in a heading.
DATE_FORMAT = '%Y-%m-%d %H:%M:%S %z'

#: A version: "x.y.z", or "x.y.z-n" with n from 2.
VERSION = r'(?:0|[1-9][0-9]*)(?:\.(?:0|[1-9][0-9]*)){2}(?:-(?:[2-9]|[1-9][0-9]+))?'

#: The prefix of a release tag: the tag of version x.y.z is vx.y.z, as Go modules need.
TAG_PREFIX = 'v'

#: A heading: its version, and its date once the entry is released.
HEADING = re.compile(rf'## ({VERSION})( - [0-9]{{4}}-[0-9]{{2}}-[0-9]{{2}} [0-9]{{2}}:[0-9]{{2}}:[0-9]{{2}} [+-][0-9]{{4}})?')

#: A word that Markdown reads as a list, a heading or a quote at the start of a line.
MARKER = re.compile(r'[-*+#>]|[0-9]+\.\Z')

SYNOPSIS = (f'{PROGRAM} [-h|--help] [-n|--dry-run] [--no-tag] [--push] '
            '[--add-entry VERSION | --modify-entry [--version VERSION]] [--summary TEXT] [--item TEXT]')

USAGE = f"""Usage: {PROGRAM} [-n] [--no-tag] [--push]
       {PROGRAM} [-n] --add-entry VERSION --summary TEXT --item TEXT [--item TEXT ...]
       {PROGRAM} [-n] --modify-entry [--version VERSION] --summary TEXT --item TEXT [--item TEXT ...]

Works on the Git repository of the current directory.

  -h, --help         print this help
  -n, --dry-run      print the changes and the git commands instead of making them
  --no-tag           make an internal release: with --push, push main alone, without a tag
  --push             also tag the release vx.y.z and push main and the tag
  --add-entry        add an entry for VERSION above the newest entry, which has to be released
  --modify-entry     replace the newest entry, which must not be released
  --version VERSION  with --modify-entry, the new version of the entry
  --summary TEXT     the summary of the entry, the commit message of its release
  --item TEXT        one change of the entry; repeat the option for further changes

An entry of CHANGELOG.md is a "## x.y.z" or "## x.y.z-n" heading, a blank line, a summary
paragraph, another blank line and "- " items. The version is x.y.z for a release of the code, and
x.y.z-n, n from 2, for a later release of the same code with changes that are not code changes. An
entry is released when its heading has a date, its version is tagged, or a commit has its summary
as the message. A TEXT starting with "-" is given as --item=TEXT.

A release works on the newest entry. Without --push, the local time is added to a heading without a
date, as in "## 0.5.1 - 2026-11-24 10:00:00 +0100", and everything is committed with the summary,
its lines joined with single spaces, as the message. With --push, the entry is committed when it is
not yet, tagged with "v" and the version of the heading, and main and the tag are pushed in one
atomic push. An x.y.z-n entry is not tagged: --push pushes main alone. With --no-tag, the entry is
an internal release: it is committed as without --push, and --push pushes main without a tag."""

#: Print the changes and the git commands instead of making them; set by -n/--dry-run.
DRY_RUN = False


def fail(message):
    """Print the message on standard error and stop with the exit status 1."""
    sys.exit(f'release: {message}')


def git(*args):
    """Run git in the repository, or print the command on a dry run; stop with git's exit status when it fails."""
    command = ['git', *args]
    if DRY_RUN:
        print(shlex.join(command))
        return
    try:
        status = subprocess.run(command, cwd=ROOT).returncode
    except OSError:
        fail('cannot run git')
    if status != 0:
        sys.exit(status if status > 0 else 1)


def read(*args):
    """The stripped output of git, run also on a dry run; the empty string when git fails."""
    try:
        result = subprocess.run(['git', *args], cwd=ROOT, capture_output=True, encoding='utf-8', errors='replace')
    except OSError:
        fail('cannot run git')
    return result.stdout.strip() if result.returncode == 0 else ''


def read_lines(name):
    """The lines of the file of the repository, split at newlines, so that joining them gives the file again."""
    try:
        with open(ROOT / name, encoding='utf-8', newline='') as file:
            return file.read().split('\n')
    except (OSError, UnicodeDecodeError):
        fail(f'cannot read {ROOT / name}')


def apply(changes):
    """Write the lines of each change, a tuple of file name, preview and lines, or print the preview on a dry run."""
    for name, preview, lines in changes:
        if DRY_RUN:
            print(preview)
            continue
        try:
            with open(ROOT / name, 'w', encoding='utf-8', newline='') as file:
                file.write('\n'.join(lines))
        except OSError:
            fail(f'cannot write {ROOT / name}')


def wrap(text, width, first, rest):
    """The text as lines of at most width columns where its words allow it, the first line indented by first and the
    others by rest. A word matching MARKER stays on the line of the word before it."""
    words = []
    for word in text.split():
        if words and MARKER.match(word):
            words[-1] += f' {word}'
        else:
            words.append(word)
    lines = []
    for word in words:
        if lines and len(f'{lines[-1]} {word}') <= width:
            lines[-1] += f' {word}'
        else:
            lines.append((rest if lines else first) + word)
    return lines


def entry(lines, index):
    """The entry number index of the CHANGELOG.md lines, 0 the newest: its version, date and summary, the date and
    the summary None when missing; None when there is no such entry."""
    starts = [number for number, line in enumerate(lines) if line.startswith('## ')]
    if index >= len(starts):
        return None
    start = starts[index]
    heading = lines[start].removesuffix('\r')
    match = HEADING.fullmatch(heading)
    if not match:
        fail(f'{ROOT / CHANGELOG}: "{heading}" is not a heading such as "## 0.8.0" or '
             '"## 0.8.0-2 - 2026-03-02 10:00:00 +0100"')

    # The summary is the paragraph between blank lines right after the heading, and not a list or a heading.
    end = next((number for number in range(start + 2, len(lines)) if not lines[number].strip()), None)
    paragraph = [] if end is None else lines[start + 2:end]
    if (not paragraph or lines[start + 1].strip() or paragraph[0].startswith('-')
            or any(line.startswith('#') for line in paragraph)):
        return match[1], match[2], None
    return match[1], match[2], ' '.join(line.strip() for line in paragraph)


def released(version, date, summary):
    """Whether the entry has a date, its version is tagged, or a commit has its summary as the message."""
    return bool(date or read('rev-parse', '-q', '--verify', f'refs/tags/{TAG_PREFIX}{version}')
                or summary in read('log', '--format=%s').split('\n'))


def main():
    """Write an entry, or check the newest one and commit, tag and push it, as the options ask."""
    global DRY_RUN, ROOT
    parser = argparse.ArgumentParser(usage=SYNOPSIS, add_help=False, allow_abbrev=False)
    parser.add_argument('-h', '--help', action='store_true')
    parser.add_argument('-n', '--dry-run', action='store_true')
    parser.add_argument('--push', action='store_true')
    parser.add_argument('--no-tag', action='store_true')
    parser.add_argument('--add-entry', metavar='VERSION')
    parser.add_argument('--modify-entry', action='store_true')
    parser.add_argument('--version')
    parser.add_argument('--summary')
    parser.add_argument('--item', action='append')
    for option, value in zip(sys.argv[1:], sys.argv[2:]):
        if option in ('--add-entry', '--version', '--summary', '--item') and len(value) > 1 and value.startswith('-'):
            parser.error(f'give a value starting with "-" as {option}=VALUE')
    args = parser.parse_args()
    if args.help:
        print(USAGE)
        return 0
    DRY_RUN = args.dry_run

    adding = args.add_entry is not None
    writing = adding or args.modify_entry
    if adding and args.modify_entry:
        parser.error('--add-entry and --modify-entry exclude each other')
    if writing and (args.push or args.no_tag):
        parser.error('--push and --no-tag do not go with an entry')
    if not writing and (args.summary is not None or args.item or args.version is not None):
        parser.error('--summary, --item and --version need --add-entry or --modify-entry')
    if adding and args.version is not None:
        parser.error('--version goes with --modify-entry')
    if writing and (args.summary is None or not args.item):
        parser.error('an entry needs --summary and at least one --item')

    top = read('rev-parse', '--show-toplevel')
    if not top:
        fail('not in a Git repository')
    ROOT = pathlib.Path(top)

    # A second changelog kept in step with CHANGELOG.md, an object with entry, change, check and stamp methods.
    companion = None

    if writing:
        summary = ' '.join(args.summary.split())
        items = [' '.join(item.split()) for item in args.item]
        if not summary or summary.startswith(('-', '#')):
            fail('the summary is empty or starts with "-" or "#"')
        if not all(items):
            fail('an item is empty')

        # Without CHANGELOG.md, the companion changelog alone holds the entries.
        lines = None
        if companion is None or (ROOT / CHANGELOG).exists():
            lines = read_lines(CHANGELOG)
        newest = companion.entry(0) if lines is None else entry(lines, 0)

        if adding:
            version, previous = args.add_entry, newest
            if newest and not released(*newest):
                fail(f'{newest[0]} is not released; change it with --modify-entry')
        else:
            if newest is None:
                fail('there is no entry; add one with --add-entry')
            if released(*newest):
                fail(f'{newest[0]} is released; add a new entry with --add-entry')
            version = newest[0] if args.version is None else args.version
            previous = None
            if version != newest[0]:
                previous = companion.entry(1) if lines is None else entry(lines, 1)
        if not re.fullmatch(VERSION, version):
            fail(f'"{version}" is not a version such as 0.8.0 or 0.8.0-2')
        # Versions compare by their numbers, a version without "-n" counting as "-1".
        if previous:
            new, old = ([int(part) for part in f'{value}-1'.replace('-', '.').split('.')[:4]]
                        for value in (version, previous[0]))
            if new <= old:
                fail(f'version {version} is not higher than {previous[0]}')
        if read('rev-parse', '-q', '--verify', f'refs/tags/{TAG_PREFIX}{version}'):
            fail(f'tag {TAG_PREFIX}{version} exists; choose another version')

        changes = []
        if lines is not None:
            block = [f'## {version}', '', *wrap(summary, 100, '', ''), '']
            block += [line for item in items for line in wrap(item, 100, '- ', '  ')]
            # The new lines end as the lines of the file do.
            ending = '\r' if any(line.endswith('\r') for line in lines) else ''
            ended = [line + ending for line in block]
            starts = [number for number, line in enumerate(lines) if line.startswith('## ')]
            if not starts:
                head = '\n'.join(lines).rstrip()
                head = [line.removesuffix('\r') + ending for line in head.split('\n')] + [ending] if head else []
                result = [*head, *ended, '']
            elif adding:
                result = [*lines[:starts[0]], *ended, ending, *lines[starts[0]:]]
            else:
                rest = [ending, *lines[starts[1]:]] if len(starts) > 1 else ['']
                result = [*lines[:starts[0]], *ended, *rest]
            changes.append((CHANGELOG, '\n'.join([f'# {CHANGELOG}:', *block]), result))
        if companion:
            replaces = None if adding else newest[0]
            changes.append(companion.change(version, summary, items, replaces, datetime.datetime.now().astimezone()))
        apply(changes)
        return 0

    lines = read_lines(CHANGELOG)
    newest = entry(lines, 0)
    if newest is None:
        fail(f'{ROOT / CHANGELOG} has no "## x.y.z" entry')
    version, date, summary = newest
    tag = TAG_PREFIX + version
    if summary is None:
        fail(f'put a summary paragraph between blank lines right after the newest heading of {ROOT / CHANGELOG}')
    if companion:
        companion.check(version, summary)

    if read('rev-parse', '-q', '--verify', f'refs/tags/{tag}'):
        fail(f'tag {tag} exists; add a new CHANGELOG.md entry first')

    # The release commit of an entry is a commit whose message is the entry's joined summary.
    committed = summary in read('log', '--format=%s').split('\n')
    dirty = read('status', '--porcelain') != ''
    if committed and dirty:
        fail(f'{version} is released; add a new CHANGELOG.md entry for the changes')
    if committed and not args.push:
        fail(f'{version} is released; add a new CHANGELOG.md entry, or publish it with --push')
    if not committed and not dirty:
        fail(f'nothing to commit for {version}')

    if not committed:
        # Date the heading of an entry that has no date.
        if date is None:
            now = datetime.datetime.now().astimezone()
            start = next(number for number, line in enumerate(lines) if line.startswith('## '))
            heading = lines[start].removesuffix('\r')
            dated = f'{heading} - {now.strftime(DATE_FORMAT)}'
            lines[start] = dated + lines[start][len(heading):]
            changes = [(CHANGELOG, f'# {CHANGELOG}: {dated}', lines)]
            if companion:
                changes.append(companion.stamp(now))
            apply(changes)
        git('add', '-A')
        git('commit', '-m', summary)
    if args.push and (args.no_tag or '-' in version):
        # An x.y.z-n entry is pushed without a tag.
        if not args.no_tag:
            print(f'{version} is a release of the same code: pushing main without a tag')
        git('push', 'origin', 'main')
    elif args.push:
        git('tag', tag)
        git('push', '--atomic', 'origin', 'main', tag)
    return 0


if __name__ == '__main__':
    sys.exit(main())
