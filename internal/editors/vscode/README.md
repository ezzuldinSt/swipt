# Swipt: debug on iPhone

Runs an app on an iPhone or iPad and debugs it with LLDB, over a cable or Wi-Fi, through the
Swipt server of this computer. The server needs a Swift toolchain on this computer for its LLDB.

```json
{ "type": "swipt", "request": "launch", "name": "Run on iPhone", "bundleId": "com.example.app" }
```

An app built on another computer, as on a Mac or by a build service, is debugged with the
sources in the workspace: they are matched to the ones the build names. Its dSYM or .ipa is
given as `program`, unless Swipt installed the app.
