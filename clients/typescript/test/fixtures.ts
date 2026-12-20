// The shared client fixtures, read from the repository's testdata/clients
// (never copied): the file every Dispatchyard client must agree on.
import { readFileSync } from "node:fs";

const PATH = new URL("../../../testdata/clients/answers.json", import.meta.url);

export function load(): any {
  const data = JSON.parse(readFileSync(PATH, "utf8"));
  for (const name of ["cases", "raised_cases", "key_cases"]) {
    if (!Array.isArray(data[name]) || data[name].length === 0) {
      throw new Error(`the fixtures file has no ${name}`);
    }
  }
  return data;
}
