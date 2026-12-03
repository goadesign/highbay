---

## 10. 📜 The Golden Rules: Working with Codegen

* ✍️ **Design First:** The guide changes the design in its draft and proposes a revision for the user to adopt. The builder implements that agreed design in its working copy and asks the guide about any design change.
* 🔄 **Regenerate:** Highbay generates the agreed design's contracts and service commands into the build base. The builder's `generate_code` call only refreshes the generated mocks of external clients. The test writer owns `eval/` during its assignment and can regenerate it by reporting or running `highbay gen -dir eval`. Regeneration keeps the Story table.
* 🧪 **Check the Builder Slice:** Run local tests as you edit. Commit your service changes on the branch named in your assignment, then call `check_project`. A passed check records that slice for assembly.
* 🚫 **Hands Off `gen/`:** Never edit the `gen/` directory by hand. Your changes will be overwritten!

