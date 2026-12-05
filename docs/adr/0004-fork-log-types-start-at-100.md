---
status: accepted
---

# The fork's own log types start at 100

Uploads of GCS files are logged under a new log type, kept apart from consume logs so that quota statistics, RPM/TPM and data export, which all read `type = 2`, never count them, and so that turning off consume logging does not hide them. Upstream numbers log types 0 to 7 and may add 8 next. Had the fork taken 8, a later upstream type 8 would collide on rebase, and log rows already stored under 8 would be read as upstream's meaning, with no way to tell the two apart after the fact. The fork therefore numbers its own log types from 100: the file upload log type is 100, and the next fork-only type takes 101.
