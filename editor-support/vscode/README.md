# Ymir for Visual Studio Code

Errors as you type, go-to-definition and syntax highlighting for
[Ymir](https://github.com/bjornaer/ymir).

It runs `ymir lsp`, so [install Ymir](https://github.com/bjornaer/ymir#install) first. If
`ymir` is not on the editor's `PATH`, set `ymir.path` to where it is.

## Building it

```bash
npm ci
npx @vscode/vsce package                        # makes ymir-language-<version>.vsix
code --install-extension ymir-language-*.vsix
```

To try a change without installing, open this folder in VS Code and press F5.

`npx @vscode/vsce publish` puts it on the marketplace. It needs the `publisher` in
`package.json` to be one you own there, and an access token for it.
