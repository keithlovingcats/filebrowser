import { describe, expect, it } from "vitest";
import { describeParts, groupParts, parsePartName } from "./partFiles.js";

const item = (name) => ({ name, path: `/relay/${name}`, source: "vps" });

describe("part file helpers", () => {
  it("parses the base name and the 1-based index", () => {
    expect(parsePartName("model.bin.part0007")).toEqual({ base: "model.bin", index: 7 });
    expect(parsePartName("模型 v1.safetensors.part0012")).toEqual({ base: "模型 v1.safetensors", index: 12 });
    expect(parsePartName("model.bin.PART0001")).toEqual({ base: "model.bin", index: 1 });
    expect(parsePartName("model.bin.part0001.tmp")).toBeNull();
    expect(parsePartName("model.bin.manifest.json")).toBeNull();
    expect(parsePartName(undefined)).toBeNull();
  });

  it("groups parts by base name in index order and reports gaps", () => {
    const groups = groupParts([
      item("b.part0002"),
      item("a.part0003"),
      item("notes.txt"),
      item("a.manifest.json"),
      item("a.part0001"),
      item("b.part0001"),
    ]);
    expect(groups.map((g) => g.base)).toEqual(["a", "b"]);
    expect(groups[0].parts.map((p) => p.name)).toEqual(["a.part0001", "a.part0003"]);
    expect(groups[0].missing).toEqual(["0002"]);
    expect(groups[1].parts.map((p) => p.name)).toEqual(["b.part0001", "b.part0002"]);
    expect(groups[1].missing).toEqual([]);
  });

  it("returns nothing for a folder without parts", () => {
    expect(groupParts([])).toEqual([]);
    expect(groupParts(undefined)).toEqual([]);
    expect(describeParts([item("x.zip")])).toEqual([]);
  });
});
