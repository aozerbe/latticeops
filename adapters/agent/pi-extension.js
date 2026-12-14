import { z } from "zod";
import { LatticeOpsClient } from "./src/client.js";
import { createTools, executeTool } from "./src/tools.js";

// Uses Pi's public registerTool contract without depending on a particular Pi package namespace.
export default function latticeopsExtension(pi) {
  const client = new LatticeOpsClient();
  for (const tool of createTools(client)) {
    for (const toolName of [tool.name, ...tool.aliases]) {
      pi.registerTool({
        name: toolName, label: tool.title, description: tool.description,
      parameters: z.toJSONSchema(tool.schema, { target: "draft-7" }),
        async execute(_toolCallId, params, signal) {
          const result = await executeTool(tool, params, signal);
          return { content: result.content, details: result.structuredContent };
        },
      });
    }
  }
}
