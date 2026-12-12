// The stand's Postgres container, by exact name only. Never pulls: the image
// must already be local (`--pull never`).

import { POSTGRES_IMAGE, RefusalError } from "./config.mjs";

/**
 * @param {import("./system.mjs").System} sys
 */
export function createDocker(sys) {
  /** @param {string[]} args */
  const docker = (args) => sys.run("docker", args);

  return {
    /** Refuses when the image is not local; never downloads it. */
    async assertImage() {
      const result = await docker(["image", "inspect", "--format", "{{.Id}}", POSTGRES_IMAGE]);
      if (result.code !== 0) {
        throw new RefusalError(
          `the image ${POSTGRES_IMAGE} is not available locally; the stand never pulls images. ` +
            `Load it yourself (for example \`docker pull ${POSTGRES_IMAGE}\`) and run up again`,
        );
      }
    },

    /**
     * The container's state: "missing", "running" or another docker status.
     * @param {string} name
     */
    async state(name) {
      const result = await docker(["container", "inspect", "--format", "{{.State.Status}}", name]);
      if (result.code !== 0) return "missing";
      return result.stdout.trim() || "unknown";
    },

    /**
     * @param {string} name
     * @param {string} envFile POSTGRES_* values; keeps the password off the command line
     */
    async start(name, envFile) {
      const result = await docker([
        "run", "-d", "--pull", "never", "--name", name,
        "--label", "lv24-brain-console-stand=1",
        "--env-file", envFile,
        "-p", "127.0.0.1::5432",
        POSTGRES_IMAGE,
      ]);
      if (result.code !== 0) throw new Error(`docker run failed: ${result.stderr.trim().split("\n").slice(-3).join(" ")}`);
    },

    /** @param {string} name */
    async resume(name) {
      const result = await docker(["start", name]);
      if (result.code !== 0) throw new Error(`docker start failed: ${result.stderr.trim()}`);
    },

    /**
     * The loopback host port published for 5432.
     * @param {string} name
     */
    async hostPort(name) {
      const result = await docker(["port", name, "5432/tcp"]);
      return parsePublishedPort(result.stdout);
    },

    /**
     * Waits until Postgres accepts connections inside the container.
     * @param {string} name
     * @param {number} [timeoutMs]
     */
    async waitReady(name, timeoutMs = 60_000) {
      const deadline = Date.now() + timeoutMs;
      while (Date.now() < deadline) {
        const result = await docker(["exec", name, "pg_isready", "-U", "brain", "-d", "brain", "-h", "127.0.0.1"]);
        if (result.code === 0) return;
        await sys.sleep(500);
      }
      throw new Error(`Postgres in ${name} did not become ready in ${timeoutMs / 1000} s`);
    },

    /**
     * Removes the container by its exact name; safe when it is gone.
     * @param {string} name
     */
    async remove(name) {
      if ((await this.state(name)) === "missing") return false;
      const result = await docker(["rm", "-f", "-v", name]);
      if (result.code !== 0) throw new Error(`docker rm failed: ${result.stderr.trim()}`);
      return true;
    },
  };
}

/**
 * The port of `docker port` output bound to 127.0.0.1 ("127.0.0.1:49153").
 * @param {string} output
 * @returns {number}
 */
export function parsePublishedPort(output) {
  for (const line of output.split(/\r?\n/)) {
    const match = /^127\.0\.0\.1:(\d+)$/.exec(line.trim());
    if (match) return Number(match[1]);
  }
  throw new Error("the Postgres container has no port published on 127.0.0.1");
}
