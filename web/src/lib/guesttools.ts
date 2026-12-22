/** What the shell of the machine is asked to run for a line the user typed. */
export function shellArgv(line: string, windows: boolean): string[] {
  return windows
    ? ['powershell.exe', '-NoProfile', '-NonInteractive', '-Command', line]
    : ['/bin/sh', '-c', line]
}

/** The last part of a Linux or Windows path. */
export const baseName = (path: string) => path.split(/[\\/]/).pop() ?? ''

/** Why a path inside the machine cannot be used, as a key of the UI's texts; '' when it can. */
export function pathProblem(path: string, windows: boolean): '' | 'full' | 'folder' {
  if (!(windows ? /^[a-z]:[\\/]/i : /^\//).test(path)) return 'full'
  return baseName(path) ? '' : 'folder'
}

/** Where an uploaded file goes: a path that ends in a folder separator gets the file's name. */
export function uploadTarget(path: string, fileName: string): string {
  return /[\\/]$/.test(path) ? path + fileName : path
}
