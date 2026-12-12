/** The package's pure step function (graphology-layout-forceatlas2/iterate.js); it ships no typings for this file. */
declare module "graphology-layout-forceatlas2/iterate.js" {
  /** The settings one step reads (the keys of the package's defaults.js). */
  export interface ForceAtlas2Settings {
    linLogMode: boolean;
    outboundAttractionDistribution: boolean;
    adjustSizes: boolean;
    edgeWeightInfluence: number;
    scalingRatio: number;
    strongGravityMode: boolean;
    gravity: number;
    slowDown: number;
    barnesHutOptimize: boolean;
    barnesHutTheta: number;
  }
  /** One step: moves the nodes of `nodes` (10 values per node) along `edges` (3 values per edge) in place. */
  export default function iterate(options: ForceAtlas2Settings, nodes: Float32Array, edges: Float32Array): void;
}
