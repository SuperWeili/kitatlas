# kitatlas (npm thin launcher)

Zero-dependency `npx` wrapper for **[KitAtlas](https://github.com/SuperWeili/kitatlas)** — never lose track of what your AI installed.

On first run, this launcher downloads the pre-built native Go binary for your OS/CPU architecture from GitHub Releases, verifies its SHA-256 checksum against `checksums.txt`, caches it in `$KITATLAS_HOME/bin` (default `~/.kitatlas/bin`), and runs it directly.

```bash
npx kitatlas scan
npx kitatlas ui
npx kitatlas plug antigravity --dry-run
```
