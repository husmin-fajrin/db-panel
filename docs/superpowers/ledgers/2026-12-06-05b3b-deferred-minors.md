# Deferred minors — plan 5b-3 part B
- Task 1 M3: a forward clock jump of a day or more lets one test process sweep another's live test directory.
- Task 1 M5: TestPortReservedAcrossInstances uses real ports 65533-65535; can flake where the ephemeral range reaches 65535.
- Task 1 M6: the parent of TestRestartRightAfterKill waits on the child's pipe, bounded only by the child's own 5-minute timeout; a SIGKILLed child can leave a mysqld behind (same as any killed rig run).
- Task 1 M7: an unusable base directory now makes reservePort try about 60k ports before failing (slower; the error still names the cause).
- Task 1 M8: the EACCES lock-file case is untested (tests run as root); it takes the same error path as the tested cases.
- Task 1 M9: SetChildSubreaper (literal 36) is Linux-only and not build-tagged, like the rest of the rig.
