const { execFileSync } = require("node:child_process");
const fs = require("node:fs");
const path = require("node:path");
const { version: extensionVersion } = require("./package.json");

const OBSERVER_VERSION_PATTERN = /^(?:dev|(?:0|[1-9]\d*)\.(?:0|[1-9]\d*)\.(?:0|[1-9]\d*))$/;

function normalizeGoos(platform) {
	if (platform === "win32") {
		return "windows";
	}
	return platform;
}

function normalizeGoarch(arch) {
	if (arch === "x64") {
		return "amd64";
	}
	return arch;
}

function observerBinaryName(goos) {
	return goos === "windows" ? "obstudio.exe" : "obstudio";
}

function resolveBuildTarget(env = process.env) {
	const goos = env.OBSTUDIO_GOOS || normalizeGoos(process.platform);
	const goarch = env.OBSTUDIO_GOARCH || normalizeGoarch(process.arch);
	const binaryName = env.OBSTUDIO_OBSERVER_BINARY_NAME || observerBinaryName(goos);

	return { binaryName, goarch, goos };
}

function getBuildPaths(extensionRoot = __dirname, env = process.env) {
	const repoRoot = path.resolve(extensionRoot, "..");
	const observerRoot = path.join(repoRoot, "observer");
	const observerOutDir = path.join(extensionRoot, "dist", "observer");
	const clientAssetsDir = path.join(observerRoot, "internal", "web", "static", "assets");
	const webviewOutDir = path.join(extensionRoot, "dist", "webview");
	const skillsOutDir = path.join(extensionRoot, "dist", "skills");
	const target = resolveBuildTarget(env);
	const observerOutBinary = path.join(observerOutDir, target.binaryName);

	return {
		clientAssetsDir,
		repoRoot,
		observerRoot,
		observerOutDir,
		observerOutBinary,
		target,
		webviewOutDir,
		skillsOutDir,
	};
}

function resetObserverOutputDirs(paths) {
	fs.rmSync(paths.observerOutDir, { force: true, recursive: true });
	fs.rmSync(paths.webviewOutDir, { force: true, recursive: true });
	fs.mkdirSync(paths.observerOutDir, { recursive: true });
	fs.mkdirSync(paths.webviewOutDir, { recursive: true });
}

function stageSkills(paths, run = execFileSync) {
	console.log("Staging embedded skills via Go...");
	run("go", ["run", "./cmd/stage-skills"], {
		cwd: paths.observerRoot,
		stdio: "inherit",
	});
	fs.rmSync(paths.skillsOutDir, { force: true, recursive: true });
	fs.cpSync(
		path.join(paths.observerRoot, "cmd", "obstudio", "_skills"),
		paths.skillsOutDir,
		{ recursive: true },
	);
	const skills = fs.readdirSync(paths.skillsOutDir, { withFileTypes: true })
		.filter((entry) => entry.isDirectory()
			&& fs.statSync(path.join(paths.skillsOutDir, entry.name, "SKILL.md"), { throwIfNoEntry: false })?.isFile())
		.map((entry) => entry.name)
		.sort();
	if (skills.length === 0) {
		throw new Error("No skills staged for the extension.");
	}
	fs.writeFileSync(path.join(path.dirname(paths.skillsOutDir), "skills-manifest.json"), JSON.stringify(skills) + "\n");
	console.log("Skills staged.");
}

function bundleCopilotSkills(paths) {
	const contributions = require("./package.json").contributes.chatSkills;
	const outputRoot = path.join(paths.skillsOutDir, "..", "copilot-skills");
	fs.rmSync(outputRoot, { recursive: true, force: true });
	for (const contribution of contributions) {
		const skillName = path.basename(path.dirname(contribution.path));
		const canonicalPath = path.join(paths.skillsOutDir, skillName, "SKILL.md");
		const source = fs.readFileSync(canonicalPath, "utf8");
		const frontmatter = source.match(/^---\r?\n[\s\S]*?\r?\n---(?:\r?\n|$)/);
		if (!frontmatter) {
			throw new Error(`Missing skill frontmatter: ${canonicalPath}`);
		}
		const destination = path.join(outputRoot, skillName, "SKILL.md");
		const skillRoot = path.dirname(destination);
		fs.mkdirSync(skillRoot, { recursive: true });
		// VS Code synchronizes only the contributed skill's directory, not siblings.
		fs.cpSync(paths.skillsOutDir, path.join(skillRoot, "bundle"), { recursive: true });
		fs.writeFileSync(destination, `${frontmatter[0]}
# ${skillName}

Read and follow [the canonical skill](./bundle/${skillName}/SKILL.md).
That file contains the complete workflow. Resolve its relative resources and
scripts from its own directory, \`bundle/${skillName}/\`, not from this entrypoint
or the application workspace. The adjacent skills and shared references are
included under \`bundle/\`; use those bundled copies for subsequent workflow steps.
`);
	}
}

function buildClientAssets(paths, run = execFileSync) {
	// Use the Go client builder (cmd/build-client) which uses esbuild's Go API.
	// No npm/Node.js required — only the Go toolchain.
	console.log("Building client assets via Go...");
	run("go", ["run", "./cmd/build-client"], {
		cwd: paths.observerRoot,
		stdio: "inherit",
	});
	for (const asset of ["main.css", "main.js", "observer-icon.svg"]) {
		fs.copyFileSync(
			path.join(paths.clientAssetsDir, asset),
			path.join(paths.webviewOutDir, asset),
		);
	}
	console.log("Client assets built.");
}

function observerBuildVersion(env = process.env) {
	const version = String(env.OBSTUDIO_OBSERVER_VERSION ?? extensionVersion).trim();
	if (!OBSERVER_VERSION_PATTERN.test(version)) {
		throw new Error(`Invalid Splunk Observability Studio build version "${version}"`);
	}
	return version;
}

function observerBuildArgs(paths, env = process.env) {
	return [
		"build",
		"-ldflags",
		`-X main.version=${observerBuildVersion(env)}`,
		"-o",
		paths.observerOutBinary,
		"./cmd/obstudio",
	];
}

function buildObserverGo(paths) {
	console.log("Building observer binary...");

	execFileSync("go", observerBuildArgs(paths), {
		cwd: paths.observerRoot,
		env: {
			...process.env,
			GOARCH: paths.target.goarch,
			GOOS: paths.target.goos,
		},
		stdio: "inherit",
	});

	fs.chmodSync(paths.observerOutBinary, 0o755);
	console.log(`Built observer binary to ${paths.observerOutBinary}`);
}

function bundleWeaverRuntime(paths) {
	console.log("Bundling Weaver validator runtime...");

	execFileSync("go", [
		"run",
		"./cmd/fetch-weaver",
		"-goos",
		paths.target.goos,
		"-goarch",
		paths.target.goarch,
		"-output",
		paths.observerOutDir,
	], {
		cwd: paths.observerRoot,
		stdio: "inherit",
	});

	console.log(`Bundled Weaver runtime into ${paths.observerOutDir}`);
}

if (require.main === module) {
	(async () => {
		const paths = getBuildPaths();
		resetObserverOutputDirs(paths);
		stageSkills(paths);
		bundleCopilotSkills(paths);
		buildClientAssets(paths);
		buildObserverGo(paths);
		bundleWeaverRuntime(paths);
	})().catch((error) => {
		console.error(error);
		process.exit(1);
	});
}

module.exports = {
	getBuildPaths,
	resolveBuildTarget,
	resetObserverOutputDirs,
	stageSkills,
	bundleCopilotSkills,
	buildClientAssets,
	buildObserverGo,
	bundleWeaverRuntime,
	observerBuildArgs,
	observerBuildVersion,
};
