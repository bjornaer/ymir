if exists('b:current_syntax')
  finish
endif

syn keyword ymirConditional else if match select
syn keyword ymirRepeat      for in while
syn keyword ymirStatement   break continue return spawn try
syn keyword ymirLabel       case
syn keyword ymirKeyword     const export func gate mut var
syn keyword ymirStructure   enum struct
syn keyword ymirInclude     import module
syn keyword ymirBoolean     true false
syn keyword ymirConstant    nil
syn keyword ymirType        int float complex bool string error
syn keyword ymirType        array map matrix chan tuple qubit qreg bit

" The names of built-in functions are ordinary identifiers unless called, and a
" member of a module can have one of them.
syn match ymirBuiltin /\.\@1<!\<\%(adjoint\|append\|chars\|close\|controlled\|copy\|delete\|discard\|enumerate\|imag\|len\|make_chan\|measure\|measure_all\|panic\|print\|range\|real\|reset\|str\)\>\ze\s*[[(]/
syn match ymirFunction /\%(\<\%(func\|gate\)\s\+\)\@<=\h\w*/
syn match ymirNumber /\<\%(0x[0-9A-Fa-f_]\+\|0o[0-7_]\+\|0b[01_]\+\|\d[0-9_]*\%(\.\d[0-9_]*\)\?\%([eE][+-]\?\d[0-9_]*\)\?i\?\)\>/

syn match  ymirBadEscape /\\./ contained
syn match  ymirEscape    /\\\%([nrt\\"0]\|u{\x\{1,6}}\)/ contained
syn region ymirString    start=/"/ skip=/\\./ end=/"/ oneline contains=ymirBadEscape,ymirEscape
syn match  ymirComment   /#.*$/ contains=ymirTodo,@Spell
syn keyword ymirTodo     TODO FIXME XXX contained

hi def link ymirConditional Conditional
hi def link ymirRepeat      Repeat
hi def link ymirStatement   Statement
hi def link ymirLabel       Label
hi def link ymirKeyword     Keyword
hi def link ymirStructure   Structure
hi def link ymirInclude     Include
hi def link ymirBoolean     Boolean
hi def link ymirConstant    Constant
hi def link ymirType        Type
hi def link ymirBuiltin     Function
hi def link ymirFunction    Function
hi def link ymirNumber      Number
hi def link ymirBadEscape   Error
hi def link ymirEscape      SpecialChar
hi def link ymirString      String
hi def link ymirComment     Comment
hi def link ymirTodo        Todo

let b:current_syntax = 'ymir'
