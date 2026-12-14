<!--
Title: a Conventional Commit. It becomes the squash commit.
  feat(gateway): accept voice notes from Telegram
  fix(store): close the rows cursor on error
  feat(schema)!: rename Event.kind to Event.type   (breaking: `!` or a BREAKING CHANGE footer)
-->

## What and why

<!-- What does this change and why is it needed? Link the issue: Fixes #123 -->

## Checklist

- [ ] `make check` passes locally
- [ ] Tests cover the change
- [ ] Docs and `CHANGELOG.md` (under **Unreleased**) are updated for changes users notice
- [ ] The title is a Conventional Commit
- [ ] Every commit is signed off (`git commit -s`, see CONTRIBUTING.md)
- [ ] No private names, persona bundles or non-redistributable assets are added
- [ ] Breaking changes are marked (`!` or a `BREAKING CHANGE:` footer) and explained below

## Breaking changes and new dependencies

<!-- Delete this section if there are none. -->
