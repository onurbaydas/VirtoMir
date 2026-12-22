import { describe, expect, it } from 'vitest'
import { baseName, pathProblem, shellArgv, uploadTarget } from './guesttools'

describe('guest tools', () => {
  it('runs a line through the shell of the machine, as one argument', () => {
    expect(shellArgv('uname -a | cat', false)).toEqual(['/bin/sh', '-c', 'uname -a | cat'])
    expect(shellArgv('Get-Date', true).at(-1)).toBe('Get-Date')
  })
  it('knows full paths of both systems', () => {
    expect(pathProblem('/etc/hosts', false)).toBe('')
    expect(pathProblem('etc/hosts', false)).toBe('full')
    expect(pathProblem('/etc/', false)).toBe('folder')
    expect(pathProblem('C:\\x.txt', true)).toBe('')
    expect(pathProblem('/x.txt', true)).toBe('full')
    expect(baseName('C:\\a\\b.txt')).toBe('b.txt')
  })
  it('gives an upload into a folder the name of the file', () => {
    expect(uploadTarget('/tmp/', 'a.conf')).toBe('/tmp/a.conf')
    expect(uploadTarget('/tmp/b.conf', 'a.conf')).toBe('/tmp/b.conf')
  })
})
