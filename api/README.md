# API definitions

Versioned protobuf definitions for the event envelope, the admin API and the plugin protocol, and the MCP tool schemas. Each change to a file here is a contract change.

MCP tool schemas are versioned per directory: `mcp/v1` holds every tool's first schemas, and `mcp/v2` only the schemas that changed since, each with a new `$id`. The broker lists each tool with its newest schemas; a newer schema accepts every older input and output, and an agent asks for a newer output in the call's arguments (such as `wait_for_answer`'s `output_version`).
