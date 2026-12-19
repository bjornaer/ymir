-- Neovim 0.11 or later starts `ymir lsp` by itself. Vim does not read this file.
if vim.lsp.enable and vim.fn.executable("ymir") == 1 then
  vim.lsp.enable("ymir")
end
