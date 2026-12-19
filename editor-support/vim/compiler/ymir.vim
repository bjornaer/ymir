" :make checks the current file, and puts its errors in the quickfix list.
let current_compiler = 'ymir'
CompilerSet makeprg=ymir\ check\ -q\ %:S
CompilerSet errorformat=%f:%l:%c:\ %m,%-G%.%#
