const config = {
    branches: ['main'],
    plugins: [
        '@semantic-release/commit-analyzer',
        '@semantic-release/release-notes-generator',
        ['@semantic-release/github', {
            // GoReleaser publishes the draft once it has every file.
            draftRelease: true,
            // The default comment links to the draft, whose address stops working then.
            successComment: 'Included in version <%= nextRelease.version %>: https://github.com/williamokano/terraform-provider-litmus-chaos/releases/tag/<%= nextRelease.gitTag %>',
        }],
    ],
}

module.exports = config
