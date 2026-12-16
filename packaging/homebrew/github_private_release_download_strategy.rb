# typed: false
# frozen_string_literal: true

require "download_strategy"
require "uri"

# Downloads a release asset of a private GitHub repository through the GitHub API
# (https://api.github.com/repos/<owner>/<repo>/releases/assets/<id>) with HOMEBREW_GITHUB_API_TOKEN.
class GitHubPrivateReleaseDownloadStrategy < CurlDownloadStrategy
  # Homebrew 7.0.17 and later call _curl_args with the URL of each request (it can be the
  # redirect target of the asset); older versions call it without arguments. `super` passes
  # the same arguments on. The token goes only to the origin of the asset URL (the GitHub API),
  # never to the storage host of the redirect.
  def _curl_args(*args)
    request_url = args.first
    extra = ["--header", "Accept: application/octet-stream"]
    extra += ["--header", "Authorization: Bearer #{github_token}"] if request_url.nil? || source_origin?(request_url)
    super + extra
  end

  private

  def source_origin?(request_url)
    request = URI(request_url.to_s)
    source = URI(url.to_s)
    [request.scheme, request.host, request.port] == [source.scheme, source.host, source.port]
  rescue URI::InvalidURIError
    false
  end

  def github_token
    token = Homebrew::EnvConfig.github_api_token.to_s.strip
    return token unless token.empty?

    raise CurlDownloadStrategyError.new(url, <<~EOS)
      HOMEBREW_GITHUB_API_TOKEN is not set.
      The Knoll release is in a private GitHub repository. Set a token that can read it, then try again:
        export HOMEBREW_GITHUB_API_TOKEN=<GitHub token>
      With the GitHub CLI: export HOMEBREW_GITHUB_API_TOKEN="$(gh auth token)"
    EOS
  end
end
