# Ymir for Vim and Neovim

Highlighting, indentation, and errors from [Ymir](https://github.com/bjornaer/ymir#install),
which has to be on your `PATH`.

**Vim 8 or later:**

```bash
git clone --depth 1 https://github.com/bjornaer/ymir /tmp/ymir
mkdir -p ~/.vim/pack/ymir/start
cp -R /tmp/ymir/editor-support/vim ~/.vim/pack/ymir/start/ymir
```

`:make` checks the file you are in and lists its errors, and `:cnext` goes to the next one.
For errors as you type, point a language server plugin at `ymir lsp`.

**Neovim:** the same, with `~/.local/share/nvim/site` in place of `~/.vim`. From version 0.11
it starts `ymir lsp` by itself: errors show as you type, and `CTRL-]` goes to a definition.

**With vim-plug,** either one: `Plug 'bjornaer/ymir', { 'rtp': 'editor-support/vim' }`. Your
configuration needs `filetype plugin indent on` and `syntax on`, which vim-plug adds.

**With lazy.nvim,** including LazyVim, save this as `~/.config/nvim/lua/plugins/ymir.lua`:

```lua
return {
  "bjornaer/ymir",
  lazy = false,
  init = function(p)
    require("lazy.core.loader").ftdetect(p.dir .. "/editor-support/vim")
  end,
  config = function(p)
    vim.opt.rtp:append(p.dir .. "/editor-support/vim")
    require("lazy.core.loader").packadd(p.dir .. "/editor-support/vim")
  end,
}
```
