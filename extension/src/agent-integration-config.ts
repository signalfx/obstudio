import * as crypto from 'node:crypto';
import * as fs from 'node:fs';
import * as path from 'node:path';

export type AgentIntegrationConfigFingerprint = {
	configurationDigest: string;
	mcpUrl: string;
	version: 1;
};

export type AgentIntegrationManagedConfig = {
	fingerprintMaterial: string;
	mcpUrl: string;
};

export function createAgentIntegrationConfigFingerprint(
	config: AgentIntegrationManagedConfig,
): AgentIntegrationConfigFingerprint {
	return {
		configurationDigest: crypto.createHash('sha256').update(config.fingerprintMaterial).digest('hex'),
		mcpUrl: config.mcpUrl,
		version: 1,
	};
}

export function shouldRefreshOwnedAgentIntegrationConfig(
	stored: unknown,
	current: AgentIntegrationManagedConfig | undefined,
): boolean {
	if (typeof stored !== 'object' || stored === null || current === undefined) {
		return false;
	}
	const candidate = stored as Partial<AgentIntegrationConfigFingerprint>;
	if (candidate.version !== 1
		|| typeof candidate.mcpUrl !== 'string'
		|| typeof candidate.configurationDigest !== 'string'
		|| !/^[a-f0-9]{64}$/.test(candidate.configurationDigest)) {
		return false;
	}
	// Ownership proof: the on-disk config is byte-identical to what obstudio last
	// wrote (at whatever URL that was). This is intentionally independent of the
	// current-vs-target URL, so an owned config left at a stale URL (e.g. a :3000
	// we wrote before the move to the fixed :17900) still qualifies for a silent
	// rewrite. A user hand-edit changes the digest, failing the proof, and falls
	// through to the visible Update prompt.
	return candidate.mcpUrl === current.mcpUrl
		&& createAgentIntegrationConfigFingerprint(current).configurationDigest
			=== candidate.configurationDigest;
}

export function agentSkillsBundleNeedsUpdate(
	installedVersion: string | undefined,
	bundleVersion: string,
	requiredSkillsPresent: boolean | undefined,
): boolean {
	return requiredSkillsPresent === false
		|| (installedVersion !== bundleVersion && (installedVersion !== undefined || requiredSkillsPresent !== undefined));
}

export function isNewerAgentSkillsBundle(installedVersion: string | undefined, bundleVersion: string): boolean {
	const releaseVersion = /^\d+\.\d+\.\d+$/;
	return installedVersion !== undefined
		&& releaseVersion.test(installedVersion)
		&& releaseVersion.test(bundleVersion)
		&& installedVersion.localeCompare(bundleVersion, 'en', { numeric: true }) > 0;
}

export function readAgentSkillsManifest(manifestPath: string): string[] {
	const skills: unknown = JSON.parse(fs.readFileSync(manifestPath, 'utf8'));
	if (!Array.isArray(skills) || skills.length === 0
		|| !skills.every((name) => typeof name === 'string' && /^[a-z0-9][a-z0-9-]*$/.test(name))) {
		throw new Error('Invalid bundled skills manifest.');
	}
	return skills;
}

export function missingAgentSkills(skillsRoot: string, skills: readonly string[]): string[] {
	return skills.filter((name) => {
		try {
			return fs.statSync(path.join(skillsRoot, name, 'SKILL.md'), { throwIfNoEntry: false })?.isFile() !== true;
		} catch {
			return true;
		}
	});
}

export function hasPreservedAgentSkillPath(skillsRoot: string, name: string): boolean {
	// The installer preserves an occupied discovery path when its backup already exists.
	const discoveryPath = path.join(skillsRoot, name);
	try {
		const backup = fs.lstatSync(path.join(skillsRoot, '.obstudio-skill-backups', name), { throwIfNoEntry: false });
		const entry = fs.lstatSync(discoveryPath, { throwIfNoEntry: false });
		return backup !== undefined && entry !== undefined
			&& (!entry.isSymbolicLink() || fs.readlinkSync(discoveryPath) !== path.join('obstudio', name));
	} catch {
		return false;
	}
}

export function caseInsensitiveHeaderValue(
	headers: Record<string, unknown> | undefined,
	name: string,
): unknown {
	const matches = Object.entries(headers ?? {}).filter(([candidate]) => (
		candidate.toLowerCase() === name.toLowerCase()
	));
	return matches.length === 1 ? matches[0][1] : undefined;
}

export function hasNoAuthorizationHeader(
	headers: Record<string, unknown> | undefined,
): boolean {
	return !Object.keys(headers ?? {}).some((candidate) => (
		candidate.toLowerCase() === 'authorization'
	));
}

function parseTOMLBasicString(value: string): string | undefined {
	try {
		const parsed: unknown = JSON.parse(value);
		return typeof parsed === 'string' ? parsed : undefined;
	} catch {
		return undefined;
	}
}

function parseTOMLString(value: string): string | undefined {
	const trimmed = value.trim();
	if (trimmed.startsWith('"')) {
		return parseTOMLBasicString(trimmed);
	}
	const literal = /^'([^']*)'$/.exec(trimmed);
	return literal?.[1];
}

function parseTOMLSimpleKey(value: string): string | undefined {
	const trimmed = value.trim();
	if (/^[A-Za-z0-9_-]+$/.test(trimmed)) {
		return trimmed;
	}
	return parseTOMLString(trimmed);
}

type TOMLTableHeader = {
	kind: 'array-table' | 'table';
	path: string[];
};

function parseTOMLTableHeader(line: string): TOMLTableHeader | undefined {
	const comment = findUnquotedCharacter(line, '#');
	const structural = (comment < 0 ? line : line.slice(0, comment)).trim();
	const startsArrayTable = structural.startsWith('[[');
	const endsArrayTable = structural.endsWith(']]');
	if (startsArrayTable !== endsArrayTable
		|| (!startsArrayTable && (!structural.startsWith('[') || !structural.endsWith(']')))) {
		return undefined;
	}
	const kind = startsArrayTable ? 'array-table' : 'table';
	const segments = splitUnquoted(
		structural.slice(kind === 'array-table' ? 2 : 1, kind === 'array-table' ? -2 : -1),
		'.',
	);
	if (segments === undefined || segments.length === 0) {
		return undefined;
	}
	const path = segments.map(parseTOMLSimpleKey);
	return path.every((segment): segment is string => segment !== undefined)
		? { kind, path }
		: undefined;
}

function tomlPathEquals(path: readonly string[], expected: readonly string[]): boolean {
	return path.length === expected.length && path.every((segment, index) => segment === expected[index]);
}

function tomlPathStartsWith(path: readonly string[], expected: readonly string[]): boolean {
	return path.length >= expected.length && expected.every((segment, index) => path[index] === segment);
}

function parseTOMLAssignment(line: string): { key: string; value: string } | undefined {
	const assignment = findUnquotedCharacter(line, '=');
	if (assignment < 0) {
		return undefined;
	}
	const key = parseTOMLSimpleKey(line.slice(0, assignment));
	if (key === undefined) {
		return undefined;
	}
	let value = line.slice(assignment + 1);
	const comment = findUnquotedCharacter(value, '#');
	if (comment >= 0) {
		value = value.slice(0, comment);
	}
	return { key, value: value.trim() };
}

type CodexAuthorizationInspection = {
	headerContainerCount: number;
	malformed: boolean;
	values: string[];
};

function inspectCodexObstudioAuthorization(section: string): CodexAuthorizationInspection {
	const values: string[] = [];
	const lines = section.split(/\r?\n/);
	let currentTable: TOMLTableHeader | undefined;
	let headerContainerCount = 0;
	let malformed = false;
	for (const line of lines) {
		const trimmed = line.trim();
		const table = parseTOMLTableHeader(line);
		if (table !== undefined) {
			currentTable = table;
			if (currentTable.kind === 'table'
				&& tomlPathEquals(currentTable.path, ['mcp_servers', 'obstudio', 'http_headers'])) {
				headerContainerCount += 1;
			}
			continue;
		}
		if (currentTable?.kind === 'table'
			&& tomlPathEquals(currentTable.path, ['mcp_servers', 'obstudio'])) {
			const assignment = parseTOMLAssignment(line);
			if (assignment?.key !== 'http_headers') {
				continue;
			}
			headerContainerCount += 1;
			const inlineValues = parseInlineAuthorizationValues(assignment.value);
			if (inlineValues === undefined) {
				malformed = true;
			} else {
				values.push(...inlineValues);
			}
			continue;
		}
		if (currentTable?.kind !== 'table'
			|| !tomlPathEquals(currentTable.path, ['mcp_servers', 'obstudio', 'http_headers'])) {
			continue;
		}
		if (trimmed === '' || trimmed.startsWith('#')) {
			continue;
		}
		const assignment = parseTOMLAssignment(line);
		if (assignment === undefined) {
			malformed = true;
			continue;
		}
		if (assignment.key.toLowerCase() !== 'authorization') {
			continue;
		}
		const value = parseTOMLString(assignment.value);
		if (value !== undefined) {
			values.push(value);
		} else {
			malformed = true;
		}
	}

	return { headerContainerCount, malformed, values };
}

export function getCodexObstudioAuthorization(section: string): string | undefined {
	const { headerContainerCount, malformed, values } = inspectCodexObstudioAuthorization(section);
	return !malformed && headerContainerCount === 1 && values.length === 1
		? values[0]
		: undefined;
}

export function codexObstudioHasNoAuthorization(section: string): boolean {
	const { headerContainerCount, malformed, values } = inspectCodexObstudioAuthorization(section);
	return !malformed && headerContainerCount <= 1 && values.length === 0;
}

export function getCodexObstudioUrl(section: string): string | undefined {
	const values: string[] = [];
	let currentTable: TOMLTableHeader | undefined;
	for (const line of section.split(/\r?\n/)) {
		const table = parseTOMLTableHeader(line);
		if (table !== undefined) {
			currentTable = table;
			continue;
		}
		if (currentTable?.kind !== 'table'
			|| !tomlPathEquals(currentTable.path, ['mcp_servers', 'obstudio'])) {
			continue;
		}
		const assignment = parseTOMLAssignment(line);
		if (assignment?.key !== 'url') {
			continue;
		}
		const value = parseTOMLString(assignment.value);
		if (value === undefined) {
			return undefined;
		}
		values.push(value);
	}
	return values.length === 1 ? values[0] : undefined;
}

function parseInlineAuthorizationValues(table: string): string[] | undefined {
	if (!table.startsWith('{')) {
		return undefined;
	}
	const closingBrace = findUnquotedCharacter(table, '}', 1);
	if (closingBrace < 0 || !/^\s*(?:#.*)?$/.test(table.slice(closingBrace + 1))) {
		return undefined;
	}
	const entries = splitUnquoted(table.slice(1, closingBrace), ',');
	if (entries === undefined) {
		return undefined;
	}

	const values: string[] = [];
	for (const entry of entries) {
		if (entry.trim() === '') {
			continue;
		}
		const assignment = parseTOMLAssignment(entry);
		if (assignment === undefined) {
			return undefined;
		}
		if (assignment.key.toLowerCase() !== 'authorization') {
			continue;
		}
		const value = parseTOMLString(assignment.value);
		if (value === undefined) {
			return undefined;
		}
		values.push(value);
	}
	return values;
}

function findUnquotedCharacter(value: string, target: string, start = 0): number {
	let quote: '"' | "'" | undefined;
	let escaped = false;
	for (let index = start; index < value.length; index += 1) {
		const character = value[index];
		if (quote === '"' && escaped) {
			escaped = false;
			continue;
		}
		if (quote === '"' && character === '\\') {
			escaped = true;
			continue;
		}
		if (quote !== undefined) {
			if (character === quote) {
				quote = undefined;
			}
			continue;
		}
		if (character === '"' || character === "'") {
			quote = character;
			continue;
		}
		if (character === target) {
			return index;
		}
	}
	return -1;
}

function splitUnquoted(value: string, separator: string): string[] | undefined {
	const parts: string[] = [];
	let quote: '"' | "'" | undefined;
	let escaped = false;
	let start = 0;
	for (let index = 0; index < value.length; index += 1) {
		const character = value[index];
		if (quote === '"' && escaped) {
			escaped = false;
			continue;
		}
		if (quote === '"' && character === '\\') {
			escaped = true;
			continue;
		}
		if (quote !== undefined) {
			if (character === quote) {
				quote = undefined;
			}
			continue;
		}
		if (character === '"' || character === "'") {
			quote = character;
			continue;
		}
		if (character === separator) {
			parts.push(value.slice(start, index));
			start = index + 1;
		}
	}
	if (quote !== undefined || escaped) {
		return undefined;
	}
	parts.push(value.slice(start));
	return parts;
}

export function getCodexObstudioSection(content: string): string | undefined {
	const lines = content.split(/\r?\n/);
	let section: string[] | undefined;
	for (const line of lines) {
		const table = parseTOMLTableHeader(line);
		if (table !== undefined) {
			if (table.kind === 'table'
				&& tomlPathEquals(table.path, ['mcp_servers', 'obstudio'])) {
				section = [line];
				continue;
			}
			if (section !== undefined
				&& tomlPathStartsWith(table.path, ['mcp_servers', 'obstudio'])
				&& (table.kind === 'table' || table.path.length > 2)) {
				section.push(line);
				continue;
			}
			if (section !== undefined) {
				break;
			}
		}
		if (section !== undefined) {
			section.push(line);
		}
	}
	return section?.join('\n');
}
