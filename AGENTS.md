# Virtual LAN development rules

- Read `doc/DEVELOPMENT.md` before making architectural or feature changes.
- Every completed development task must update the progress log in
  `doc/DEVELOPMENT.md` in the same change set.
- A progress entry records the date, implemented behavior, verification,
  remaining risks, and the next recommended task.
- Do not report a task complete until relevant tests, `go vet ./...`, and the
  documentation update have been completed, or the exact unverified item has
  been recorded.
- Preserve the security boundary documented in `doc/DEVELOPMENT.md`; remote
  desktop, screen sharing, keyboard/mouse control, clipboard control, and
  RDP/VNC integration are permanently out of scope and must not be added.
- Features involving file access or audio require explicit user consent.
