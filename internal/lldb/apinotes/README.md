`Dispatch.apinotes` and `os.apinotes` are from the Swift project, https://github.com/swiftlang/swift,
`apinotes/` at the tag `swift-6.4.2-RELEASE`, unchanged. Copyright (c) the Swift project authors,
licensed under the Apache License 2.0 with Runtime Library Exception: https://swift.org/LICENSE.txt

Swift's compiler takes them from its toolchain for Apple's platforms, and its toolchain for
Windows has none. Without them the SDK's Dispatch and os do not read as the modules built on
them expect, Foundation and UIKit among them.
