---
section: fixes
group: Networking
---
- **Data sources no longer leave connections to the vector database open.** Every search or store on a pgvector or Redis data source opened connections to the database that were not closed afterwards. A busy installation could reach the database's connection limit, and searches then failed. The connections are now closed after each call, also when the call fails. The same applies to vector calls on Pinecone and to metadata and namespace calls on pgvector.
