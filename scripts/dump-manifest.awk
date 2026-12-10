# What a plain-format pg_dump holds (H4, ADR-0012). backup.sh appends this
# summary to each dump as "-- mcpkg-manifest" comment lines, and
# restore-drill.sh checks the dump, then the restored database, against it.
#
#   awk -f scripts/dump-manifest.awk DUMP                 summarize DUMP
#   awk -v mode=recorded -f scripts/dump-manifest.awk DUMP
#                                    print the summary backup.sh appended
#
# The summary has a line per table ("rows TABLE N") and per sequence
# ("seq NAME VALUE"), the counts of policies and of privilege statements, and
# a line per role that those name ("role NAME"). Lines come in no particular
# order: sort them before comparing. Plain POSIX awk, so mawk runs it.

# addroles: record the roles in a list such as "a, b WITH GRANT OPTION".
function addroles(list,    n, k, parts, r) {
  sub(/;.*$/, "", list)
  sub(/ USING \(.*$/, "", list)
  sub(/ WITH .*$/, "", list)
  sub(/ GRANTED BY .*$/, "", list)
  n = split(list, parts, ",")
  for (k = 1; k <= n; k++) {
    r = parts[k]
    gsub(/^[ \t]+/, "", r)
    gsub(/[ \t]+$/, "", r)
    sub(/^GROUP /, "", r)
    if (r == "" || r == "PUBLIC" || r == "CURRENT_USER" || r == "CURRENT_ROLE" || r == "SESSION_USER")
      continue
    roles[r] = 1
  }
}

# roles_after: record the roles that follow the last kw (" TO ", " FROM ") in s.
function roles_after(s, kw,    i, j) {
  i = 0
  while ((j = index(substr(s, i + 1), kw)) > 0)
    i += j
  if (i > 0)
    addroles(substr(s, i + length(kw)))
}

# COPY data: one line per row, up to a line holding only "\.". Rows can hold
# any text, so nothing inside a COPY block counts as a statement.
copying {
  if ($0 == "\\.")
    copying = 0
  else
    rows[table]++
  next
}

/^COPY / {
  table = $2
  if (!(table in rows))
    rows[table] = 0
  copying = 1
  next
}

mode == "recorded" {
  if (substr($0, 1, 18) == "-- mcpkg-manifest ")
    print substr($0, 19)
  next
}

/^CREATE POLICY / {
  policies++
  i = index($0, " TO ")
  if (i > 0)
    addroles(substr($0, i + 4))
  next
}

/^GRANT / {
  grants++
  roles_after($0, " TO ")
  next
}

/^REVOKE / {
  grants++
  roles_after($0, " FROM ")
  next
}

/^ALTER DEFAULT PRIVILEGES / {
  grants++
  i = index($0, " FOR ROLE ")
  if (i > 0) {
    s = substr($0, i + 10)
    sub(/ (IN SCHEMA|GRANT|REVOKE) .*$/, "", s)
    addroles(s)
  }
  if (index($0, " GRANT ") > 0)
    roles_after($0, " TO ")
  else
    roles_after($0, " FROM ")
  next
}

/^SELECT pg_catalog\.setval\('/ {
  s = $0
  sub(/^SELECT pg_catalog\.setval\('/, "", s)
  name = s
  sub(/'.*$/, "", name)
  value = s
  sub(/^[^,]*, /, "", value)
  sub(/[,)].*$/, "", value)
  seqs[name] = value
  next
}

END {
  if (mode == "recorded")
    exit
  for (t in rows)
    printf "rows %s %d\n", t, rows[t]
  for (q in seqs)
    printf "seq %s %s\n", q, seqs[q]
  printf "policies %d\n", policies
  printf "grants %d\n", grants
  for (r in roles)
    printf "role %s\n", r
}
