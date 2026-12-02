import { dirname } from 'path'
import { fileURLToPath } from 'url'
import { FlatCompat } from '@eslint/eslintrc'

const __filename = fileURLToPath(import.meta.url)
const __dirname = dirname(__filename)

const compat = new FlatCompat({
	baseDirectory: __dirname,
})

const eslintConfig = [
	// Generated files: the build output and Next's own type stub.
	{ ignores: ['.next/**', 'next-env.d.ts'] },
	...compat.extends('next/core-web-vitals', 'next/typescript'),
]

export default eslintConfig
