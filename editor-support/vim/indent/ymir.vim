if exists('b:did_indent')
  finish
endif
let b:did_indent = 1

setlocal indentexpr=YmirIndent() indentkeys=0},0),0],o,O
let b:undo_indent = 'setlocal indentexpr< indentkeys<'

" One level in after an open bracket, and one out at a closing one.
function! YmirIndent() abort
  let prev = prevnonblank(v:lnum - 1)
  let opens = getline(prev) =~# '[{(\[]\s*\(#.*\)\?$'
  let closes = getline(v:lnum) =~# '^\s*[])}]'
  return prev == 0 ? 0 : indent(prev) + (opens - closes) * shiftwidth()
endfunction
